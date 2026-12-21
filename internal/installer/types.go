package installer

import (
	"errors"
	"regexp"
	"time"

	"github.com/a3ho/SpinShareBrowser/internal/fsguard"
)

const (
	MaxArchiveBytes          = 512 * 1024 * 1024
	MaxUnpackedBytes         = 2 * 1024 * 1024 * 1024
	MaxSingleFileBytes       = 512 * 1024 * 1024
	MaxChartSRTBBytes        = 32 * 1024 * 1024
	MaxZipEntries            = 4096
	MaxDeleteAudioFiles      = 4096
	MaxTransactionBytes      = 8 * 1024 * 1024
	MaxActiveJobs            = 128
	MaxStoredJobs            = 256
	MaxRequestHistory        = 65536
	DownloadWorkers          = 2
	MaxReadyArchives         = 2
	MaxRedirects             = 3
	JobDownloadTimeout       = 15 * time.Minute
	DownloadConnectTimeout   = 30 * time.Second
	StreamChunkBytes         = 256 * 1024
	IndexMaxDirectoryEntries = 65536
	IndexMaxEntries          = 32768
	IndexMaxBytes            = 2 * 1024 * 1024 * 1024
	IndexTimeout             = 30 * time.Second
	TransactionFileName      = ".spinshare-install-transaction.json"
	DefaultDownloadURLFmt    = "https://spinsha.re/api/song/%d/download"
)

var (
	reFileRef        = regexp.MustCompile(`^spinshare_[a-f0-9]{1,64}$`)
	reFileRefCI      = regexp.MustCompile(`(?i)^spinshare_[a-f0-9]{1,64}$`)
	reSRTBFile       = regexp.MustCompile(`(?i)^(spinshare_[a-f0-9]{1,64})\.srtb$`)
	reZipFilename    = regexp.MustCompile(`(?i)^spinshare_[a-f0-9]{1,64}\.zip$`)
	reStageTemp      = regexp.MustCompile(`(?i)^(?:AlbumArt/|AudioClips/)?\.spinshare-stage-[a-f0-9]{8}\.tmp$`)
	reRollbackTemp   = regexp.MustCompile(`(?i)^(?:AlbumArt/|AudioClips/)?\.spinshare-rollback-[a-f0-9]{8}\.tmp$`)
	reMD5Hex         = regexp.MustCompile(`(?i)^[a-f0-9]{32}$`)
	reZipReservedWin = regexp.MustCompile(`(?i)^(CON|PRN|AUX|NUL|COM[1-9]|LPT[1-9])(?:\.|$)`)
)

// DomainError carries a structured machine-readable error code matching v2.4.0 contracts.
type DomainError struct {
	Code    string
	Message string
	Cause   error
}

func (e *DomainError) Error() string {
	if e.Code != "" && e.Message != "" {
		return e.Code + ": " + e.Message
	}
	if e.Message != "" {
		return e.Message
	}
	if e.Cause != nil {
		if e.Code != "" {
			return e.Code + ": " + e.Cause.Error()
		}
		return e.Cause.Error()
	}
	return e.Code
}

func (e *DomainError) Unwrap() error { return e.Cause }

func newErr(code, msg string, cause error) error {
	return &DomainError{Code: code, Message: msg, Cause: cause}
}

// ErrorCode extracts the structured error code if err is a *DomainError.
func ErrorCode(err error) string {
	var de *DomainError
	if errors.As(err, &de) {
		return de.Code
	}
	return ""
}

// InstallLimits allows tests to override size/entry limits without allocating gigabytes.
type InstallLimits struct {
	MaxArchiveBytes    int64
	MaxUnpackedBytes   int64
	MaxSingleFileBytes int64
	MaxEntries         int
}

// DefaultLimits returns production safety limits.
func DefaultLimits() InstallLimits {
	return InstallLimits{
		MaxArchiveBytes:    MaxArchiveBytes,
		MaxUnpackedBytes:   MaxUnpackedBytes,
		MaxSingleFileBytes: MaxSingleFileBytes,
		MaxEntries:         MaxZipEntries,
	}
}

// TransactionArchive records the archive file identity for post-commit cleanup.
type TransactionArchive struct {
	Path     string               `json:"path"`
	Identity fsguard.FileIdentity `json:"identity"`
}

// TransactionFile describes one staged file replacement inside a 2PC install.
type TransactionFile struct {
	Target  string                `json:"target"`
	Temp    string                `json:"temp"`
	Backup  *string               `json:"backup"`
	Old     *fsguard.FileIdentity `json:"old"`
	New     fsguard.FileIdentity  `json:"new"`
	OldMode *uint32               `json:"oldMode"`
}

// InstallTransaction is persisted atomically as .spinshare-install-transaction.json.
type InstallTransaction struct {
	SchemaVersion int                `json:"schemaVersion"`
	Phase         string             `json:"phase"` // "installing" | "committed"
	Archive       TransactionArchive `json:"archive"`
	Files         []TransactionFile  `json:"files"`
}

// PresenceValue represents chart installation state: "installed", "missing", or "different".
type PresenceValue string

const (
	PresenceInstalled PresenceValue = "installed"
	PresenceMissing   PresenceValue = "missing"
	PresenceDifferent PresenceValue = "different"
)

// ChartCheckRequest asks for targeted local verification of one chart.
type ChartCheckRequest struct {
	SongID        int64  `json:"songId"`
	FileReference string `json:"fileReference"`
	UpdateHash    string `json:"updateHash"`
}

// ChartCheckResult reports one targeted local verification outcome.
type ChartCheckResult struct {
	SongID    int64         `json:"songId"`
	Installed PresenceValue `json:"installed"`
	LocalHash string        `json:"localHash,omitempty"`
}

// IndexedChart is one .srtb file discovered in the install directory.
type IndexedChart struct {
	FileReference string `json:"fileReference"`
	UpdateHash    string `json:"updateHash"`
}

// IndexResponse is returned by IndexInstallations.
type IndexResponse struct {
	SettingsRevision string         `json:"settingsRevision"`
	Installations    []IndexedChart `json:"installations"`
}

// DeleteResult is returned by DeleteChart.
type DeleteResult struct {
	SettingsRevision string `json:"settingsRevision"`
	SongID           int64  `json:"songId"`
	Deleted          bool   `json:"deleted"`
	FilesDeleted     int    `json:"filesDeleted"`
}

// JobState is the lifecycle state of a queued download/install job.
type JobState string

const (
	JobQueued      JobState = "queued"
	JobDownloading JobState = "downloading"
	JobValidating  JobState = "validating"
	JobExtracting  JobState = "extracting"
	JobComplete    JobState = "complete"
	JobError       JobState = "error"
)

// IsActive reports whether s is a non-terminal state.
func (s JobState) IsActive() bool {
	return s == JobQueued || s == JobDownloading || s == JobValidating || s == JobExtracting
}

// JobSnapshot is a thread-safe UI representation of an install job.
type JobSnapshot struct {
	ID              string   `json:"id"`
	Seq             uint64   `json:"seq"`
	SongID          int64    `json:"songId"`
	Title           string   `json:"title,omitempty"`
	FileReference   string   `json:"fileReference,omitempty"`
	InstalledHash   string   `json:"installedHash,omitempty"`
	State           JobState `json:"state"`
	DownloadedBytes int64    `json:"downloadedBytes"`
	TotalBytes      int64    `json:"totalBytes"`
	FilesExtracted  int      `json:"filesExtracted"`
	TotalFiles      int      `json:"totalFiles"`
	ErrorCode       string   `json:"errorCode,omitempty"`
	ErrorMessage    string   `json:"errorMessage,omitempty"`
	CreatedAtMS     int64    `json:"createdAt"`
	UpdatedAtMS     int64    `json:"updatedAt"`
}

// ActivitySnapshot summarizes active and recent queue activity for the bottom dock & maintenance checks.
type ActivitySnapshot struct {
	ActiveJobs int           `json:"activeJobs"`
	Exiting    bool          `json:"exiting"`
	Jobs       []JobSnapshot `json:"jobs"`
}
