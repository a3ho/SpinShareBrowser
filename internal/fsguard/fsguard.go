package fsguard

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	MaxPathLength        = 4096
	MaxIdentityFileBytes = 512 * 1024 * 1024
	OwnerMarkerName      = ".spinshare-owner.json"
	MaxOwnerMarkerBytes  = 4096
)

var (
	ErrUnsafePath      = errors.New("unsafe path")
	ErrReparsePoint    = errors.New("reparse point or symlink rejected")
	ErrHardLink        = errors.New("hard-linked file rejected")
	ErrDisallowedDrive = errors.New("network, optical, or unknown drive rejected")
	ErrPathOverlap     = errors.New("directories must not overlap")
	ErrDuplicateKey    = errors.New("duplicate JSON object key")
	ErrInvalidJSON     = errors.New("invalid JSON payload")
	ErrFileChanged     = errors.New("file changed during read")

	// Windows reserved device names including Unicode superscript digits ¹²³.
	reReservedWinName = regexp.MustCompile(`(?i)^(CON|PRN|AUX|NUL|COM[1-9\x{00b9}\x{00b2}\x{00b3}]|LPT[1-9\x{00b9}\x{00b2}\x{00b3}])(?:\.|$)`)
)

// FileIdentity is the 5-tuple [dev, ino, size, mtime_ns, sha256] persisted in
// 2PC install transactions and crash recovery checks.
type FileIdentity struct {
	Dev     uint64
	Ino     uint64
	Size    int64
	MtimeNS int64
	SHA256  string
}

func (id FileIdentity) MarshalJSON() ([]byte, error) {
	arr := [5]any{id.Dev, id.Ino, id.Size, id.MtimeNS, id.SHA256}
	return json.Marshal(arr)
}

func (id *FileIdentity) UnmarshalJSON(data []byte) error {
	var raw [5]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var dev, ino uint64
	var size, mtime int64
	var sum string
	if err := json.Unmarshal(raw[0], &dev); err != nil {
		return err
	}
	if err := json.Unmarshal(raw[1], &ino); err != nil {
		return err
	}
	if err := json.Unmarshal(raw[2], &size); err != nil || size < 0 {
		return ErrInvalidJSON
	}
	if err := json.Unmarshal(raw[3], &mtime); err != nil {
		return err
	}
	if err := json.Unmarshal(raw[4], &sum); err != nil || !IsHex64(sum) {
		return ErrInvalidJSON
	}
	*id = FileIdentity{Dev: dev, Ino: ino, Size: size, MtimeNS: mtime, SHA256: sum}
	return nil
}

// Equal returns true if both 5-tuples are identical.
func (id FileIdentity) Equal(other FileIdentity) bool {
	return id.Dev == other.Dev &&
		id.Ino == other.Ino &&
		id.Size == other.Size &&
		id.MtimeNS == other.MtimeNS &&
		id.SHA256 == other.SHA256
}

// DirID is the 2-tuple [dev, ino] identifying a directory on disk.
type DirID struct {
	Dev uint64
	Ino uint64
}

// FileStat describes metadata inspected without following reparse points.
type FileStat struct {
	IsDir     bool
	IsReparse bool
	Nlink     uint32
	Dev       uint64
	Ino       uint64
	Size      int64
	MtimeNS   int64
}

func (d DirID) MarshalJSON() ([]byte, error) {
	return json.Marshal([2]uint64{d.Dev, d.Ino})
}

func (d *DirID) UnmarshalJSON(data []byte) error {
	var raw [2]uint64
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*d = DirID{Dev: raw[0], Ino: raw[1]}
	return nil
}

// OwnerMarker records ownership of app-managed subdirectories (WebView2, Temp).
type OwnerMarker struct {
	SchemaVersion int    `json:"schemaVersion"`
	AppID         string `json:"appId"`
	Component     string `json:"component"`
	DirectoryID   DirID  `json:"directoryId"`
}

// IsHex32 reports whether s is exactly 32 lowercase hexadecimal characters.
func IsHex32(s string) bool {
	return isLowerHex(s, 32)
}

// IsHex64 reports whether s is exactly 64 lowercase hexadecimal characters.
func IsHex64(s string) bool {
	return isLowerHex(s, 64)
}

func isLowerHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for i := 0; i < n; i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// RandomHex returns n random bytes hex-encoded (length 2*n lowercase hex chars).
func RandomHex(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// ValidateSegment validates a single Windows path segment against control chars,
// illegal characters, trailing dots/spaces, dot traversal, and reserved device names.
func ValidateSegment(seg string) error {
	if seg == "" || seg == "." || seg == ".." {
		return fmt.Errorf("%w: empty or dot segment", ErrUnsafePath)
	}
	last := seg[len(seg)-1]
	if last == ' ' || last == '.' {
		return fmt.Errorf("%w: trailing space or dot in %q", ErrUnsafePath, seg)
	}
	for _, r := range seg {
		if r < 32 || strings.ContainsRune(`<>:"|?*/\`, r) {
			return fmt.Errorf("%w: illegal character in %q", ErrUnsafePath, seg)
		}
	}
	if reReservedWinName.MatchString(seg) {
		return fmt.Errorf("%w: reserved Windows name %q", ErrUnsafePath, seg)
	}
	return nil
}

// PathsOverlap reports whether normalized paths a and b are equal or one is an ancestor of the other.
// Existing path prefixes are expanded via GetLongPathNameW on Windows so 8.3 short aliases match.
func PathsOverlap(a, b string) bool {
	na := normalizeOverlapPath(a)
	nb := normalizeOverlapPath(b)
	if na == nb {
		return true
	}
	sep := string(filepath.Separator)
	if !strings.HasSuffix(na, sep) {
		na += sep
	}
	if !strings.HasSuffix(nb, sep) {
		nb += sep
	}
	return strings.HasPrefix(na, nb) || strings.HasPrefix(nb, na)
}

// DecodeStrictJSON decodes UTF-8 JSON rejecting duplicate keys, trailing data, and NaN/Inf.
func DecodeStrictJSON(raw []byte, dst any) error {
	if err := checkNoDuplicateJSONKeys(raw); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidJSON, err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return fmt.Errorf("%w: trailing data", ErrInvalidJSON)
	}
	return nil
}

func checkNoDuplicateJSONKeys(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	return walkJSONToken(dec)
}

func walkJSONToken(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidJSON, err)
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := make(map[string]struct{})
		for dec.More() {
			kTok, err := dec.Token()
			if err != nil {
				return fmt.Errorf("%w: %v", ErrInvalidJSON, err)
			}
			key, ok := kTok.(string)
			if !ok {
				return ErrInvalidJSON
			}
			if _, dup := seen[key]; dup {
				return fmt.Errorf("%w: %q", ErrDuplicateKey, key)
			}
			seen[key] = struct{}{}
			if err := walkJSONToken(dec); err != nil {
				return err
			}
		}
		_, err := dec.Token() // consume '}'
		return err
	case '[':
		for dec.More() {
			if err := walkJSONToken(dec); err != nil {
				return err
			}
		}
		_, err := dec.Token() // consume ']'
		return err
	default:
		return ErrInvalidJSON
	}
}

// MarshalCompactJSON encodes v as compact JSON with a trailing newline (no HTML escaping).
func MarshalCompactJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// SHA256Bytes returns the lowercase hex SHA-256 of data.
func SHA256Bytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// EnsureOwnerMarker creates dir (if missing) and writes or validates its .spinshare-owner.json marker.
func EnsureOwnerMarker(dir, component string) (DirID, error) {
	cleanDir, err := ValidateDirectorySyntax(dir)
	if err != nil {
		return DirID{}, err
	}
	if err := ValidateDirectory(cleanDir); err != nil {
		return DirID{}, err
	}
	if err := os.MkdirAll(cleanDir, 0o700); err != nil {
		return DirID{}, err
	}
	guard, err := PinDirectory(cleanDir)
	if err != nil {
		return DirID{}, err
	}
	defer guard.Close()

	dirID, err := GetDirID(cleanDir)
	if err != nil {
		return DirID{}, err
	}
	markerPath := filepath.Join(cleanDir, OwnerMarkerName)
	existing, err := ReadOwnerMarker(cleanDir, component)
	if err == nil && existing == dirID {
		return dirID, nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return DirID{}, err
	}
	marker := OwnerMarker{
		SchemaVersion: 1,
		AppID:         "SpinShareBrowser",
		Component:     component,
		DirectoryID:   dirID,
	}
	raw, err := MarshalCompactJSON(marker)
	if err != nil {
		return DirID{}, err
	}
	if err := AtomicWriteFile(markerPath, raw, ""); err != nil {
		return DirID{}, err
	}
	return dirID, nil
}

// ReadOwnerMarker validates dir/.spinshare-owner.json against expected component and actual directory ID.
func ReadOwnerMarker(dir, expectedComponent string) (DirID, error) {
	dirID, err := GetDirID(dir)
	if err != nil {
		return DirID{}, err
	}
	markerPath := filepath.Join(dir, OwnerMarkerName)
	raw, err := ReadSafeRegularFile(markerPath, MaxOwnerMarkerBytes)
	if err != nil {
		return DirID{}, err
	}
	var marker OwnerMarker
	if err := DecodeStrictJSON(raw, &marker); err != nil {
		return DirID{}, fmt.Errorf("%w: invalid owner marker", ErrUnsafePath)
	}
	if marker.SchemaVersion != 1 || marker.AppID != "SpinShareBrowser" || marker.Component != expectedComponent {
		return DirID{}, fmt.Errorf("%w: owner marker metadata mismatch", ErrUnsafePath)
	}
	if marker.DirectoryID.Ino != dirID.Ino ||
		(marker.DirectoryID.Dev != dirID.Dev && marker.DirectoryID.Dev != uint64(uint32(dirID.Dev))) {
		return DirID{}, fmt.Errorf("%w: owner marker directoryId mismatch", ErrUnsafePath)
	}
	return dirID, nil
}
