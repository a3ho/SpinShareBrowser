// Packaging tool for SpinShare Browser v3 (Windows x64).
// Builds the frontend, embeds Windows PE version/icon/manifest resources via tc-hib/winres,
// compiles a zero-CGO single-binary SpinShareBrowser.exe, compiles the Inno Setup installer,
// and writes SHA-256 checksums, deterministic source archive, and build provenance manifest.
package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tc-hib/winres"
	"github.com/tc-hib/winres/version"
	"golang.org/x/sys/windows"
)

const (
	appName             = "SpinShare Browser"
	innoVersion         = "7.1.0"
	innoSHA256          = "0362a383ed217d4c4239b5933866dd96d3eb2102737da92f80f6057a4b40df2f"
	innoURL             = "https://github.com/jrsoftware/issrc/releases/download/is-7_1_0/innosetup-7.1.0-x64.exe"
	webview2URL         = "https://go.microsoft.com/fwlink/p/?LinkId=2124703"
	licenseFileName     = "THIRD-PARTY-LICENSES.txt"
	maxDownloadBytes    = 64 * 1024 * 1024
	deterministicYear   = 2026
	deterministicMonth  = 12
	deterministicDay    = 15
)

type gitRevision struct {
	Commit *string `json:"commit"`
	Dirty  *bool   `json:"dirty"`
}

type toolRecord struct {
	File        string  `json:"file"`
	Version     *string `json:"version"`
	FileVersion *string `json:"fileVersion,omitempty"`
	SHA256      string  `json:"sha256"`
}

type artifactRecord struct {
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

type buildManifest struct {
	SchemaVersion int                       `json:"schemaVersion"`
	Version       string                    `json:"version"`
	Purpose       string                    `json:"purpose"`
	Source        map[string]any            `json:"source"`
	Toolchain     map[string]string         `json:"toolchain"`
	Tools         map[string]toolRecord     `json:"tools"`
	Artifacts     map[string]artifactRecord `json:"artifacts"`
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "Build failed: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	qaFlag := flag.Bool("qa", false, "Build unpublished verification artifacts in build/qa.")
	outputDirFlag := flag.String("output-dir", "", "QA output directory under build/qa or .qa.")
	preflightFlag := flag.Bool("preflight", false, "Verify environment and release eligibility without building.")
	skipFrontendFlag := flag.Bool("skip-frontend", false, "Reuse existing frontend/dist without running npm build.")
	flag.Parse()

	if runtime.GOOS != "windows" || runtime.GOARCH != "amd64" {
		return errors.New("Windows x64 (amd64) is required for packaging")
	}

	root, err := findRepoRoot()
	if err != nil {
		return err
	}

	verBytes, err := os.ReadFile(filepath.Join(root, "VERSION"))
	if err != nil {
		return fmt.Errorf("read VERSION: %w", err)
	}
	appVer := strings.TrimSpace(string(verBytes))
	if !isSemVer(appVer) {
		return fmt.Errorf("invalid VERSION %q", appVer)
	}

	destDir, err := resolveOutputDir(root, *outputDirFlag, *qaFlag)
	if err != nil {
		return err
	}

	rev, err := readGitRevision(root, !*qaFlag)
	if err != nil {
		return err
	}

	if !*qaFlag {
		if err := checkReleaseEligibility(root, destDir, appVer, rev); err != nil {
			return err
		}
	}

	if *preflightFlag {
		mode := "unpublished release"
		if *qaFlag {
			mode = "QA build"
		}
		fmt.Printf("Preflight passed: %s (%s, %s/%s)\n", appVer, mode, runtime.Version(), runtime.GOARCH)
		return nil
	}

	unlock, err := acquireBuildLock(root)
	if err != nil {
		return err
	}
	defer unlock()

	// Step 1: Ensure Inno Setup + WebView2 bootstrapper are present and signature-verified.
	isccPath, bootstrapperPath, err := ensureBuildTools(root)
	if err != nil {
		return err
	}

	// Step 2: Build React + TypeScript frontend unless skipped.
	if !*skipFrontendFlag {
		fmt.Println("Building frontend (TypeScript + Vite)...")
		if err := runCmd(filepath.Join(root, "frontend"), nil, "npm.cmd", "run", "build"); err != nil {
			return fmt.Errorf("frontend build failed: %w", err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "frontend", "dist", "index.html")); err != nil {
		return errors.New("frontend/dist/index.html missing after frontend build")
	}

	// Step 3: Embed PE version info, 10-size icon, and DPI-aware manifest via tc-hib/winres.
	sysoPath := filepath.Join(root, "rsrc_windows_amd64.syso")
	if err := generateSyso(root, appVer, sysoPath); err != nil {
		return fmt.Errorf("generate Windows resource .syso: %w", err)
	}
	defer os.Remove(sysoPath)

	workRoot := "build"
	if *qaFlag {
		workRoot = filepath.Join("build", "qa-work")
	}
	payloadDir := filepath.Join(root, workRoot, "windows", "SpinShareBrowser")
	if err := os.RemoveAll(payloadDir); err != nil {
		return err
	}
	if err := os.MkdirAll(payloadDir, 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return err
	}

	// Step 4: Compile zero-CGO single-binary SpinShareBrowser.exe.
	exePath := filepath.Join(payloadDir, "SpinShareBrowser.exe")
	fmt.Println("Compiling zero-CGO Windows binary SpinShareBrowser.exe...")
	env := append(os.Environ(), "CGO_ENABLED=0", "GOOS=windows", "GOARCH=amd64")
	if err := runCmd(root, env, "go", "build",
		"-trimpath",
		"-tags", "production",
		"-ldflags=-s -w -H=windowsgui",
		"-o", exePath,
		".",
	); err != nil {
		return fmt.Errorf("go build failed: %w", err)
	}

	// Step 5: Assemble runtime licenses & program-files.iss include.
	notices, err := assembleNotices(root, appVer)
	if err != nil {
		return err
	}
	noticePath := filepath.Join(root, workRoot, licenseFileName)
	if err := os.WriteFile(noticePath, notices, 0o644); err != nil {
		return err
	}

	licenseRoot, err := os.ReadFile(filepath.Join(root, "LICENSE"))
	if err != nil {
		return err
	}
	wv2License, err := os.ReadFile(filepath.Join(root, "licenses", "webview2-runtime-license.txt"))
	if err != nil {
		return err
	}
	for name, data := range map[string][]byte{
		"LICENSE":              licenseRoot,
		licenseFileName:        notices,
		"WEBVIEW2-LICENSE.txt": wv2License,
	} {
		if err := os.WriteFile(filepath.Join(payloadDir, name), data, 0o644); err != nil {
			return err
		}
	}

	progFilesIss := filepath.Join(root, workRoot, "windows", "program-files.iss")
	if err := writeProgramFilesIss(payloadDir, progFilesIss); err != nil {
		return err
	}

	// Step 6: Run Inno Setup compiler (ISCC.exe).
	fmt.Println("Compiling Inno Setup installer...")
	issPath := filepath.Join(root, "packaging", "windows.iss")
	if err := runCmd(root, nil, isccPath,
		"/Qp",
		"/DPayloadDir="+payloadDir,
		"/DProgramFilesInclude="+progFilesIss,
		"/DWebView2Bootstrapper="+bootstrapperPath,
		"/DRuntimeLicenseFile="+noticePath,
		"/DOutputDir="+destDir,
		"/DAppVersion="+appVer,
		issPath,
	); err != nil {
		return fmt.Errorf("ISCC failed: %w", err)
	}

	// Step 7: Write .sha256 sidecar, deterministic source archive, and build provenance manifest.
	base := fmt.Sprintf("SpinShareBrowser-%s", appVer)
	setupName := base + "-windows-x64-setup.exe"
	setupPath := filepath.Join(destDir, setupName)
	setupHash, err := sha256File(setupPath)
	if err != nil {
		return err
	}
	checksumName := setupName + ".sha256"
	checksumPath := filepath.Join(destDir, checksumName)
	if err := os.WriteFile(checksumPath, []byte(setupHash+"  "+setupName+"\n"), 0o644); err != nil {
		return err
	}

	sourceZipName := base + "-source.zip"
	sourceZipPath := filepath.Join(destDir, sourceZipName)
	sourceHashes, err := writeSourceArchive(root, appVer, sourceZipPath)
	if err != nil {
		return err
	}

	nodeVer, _ := cmdOutput(root, "node", "--version")
	innoRec, err := makeToolRecord(isccPath, strPtr(innoVersion))
	if err != nil {
		return err
	}
	wv2Rec, err := makeToolRecord(bootstrapperPath, nil)
	if err != nil {
		return err
	}

	artifacts := map[string]artifactRecord{}
	for _, p := range []string{setupPath, checksumPath, sourceZipPath} {
		h, err := sha256File(p)
		if err != nil {
			return err
		}
		st, err := os.Stat(p)
		if err != nil {
			return err
		}
		artifacts[filepath.Base(p)] = artifactRecord{SHA256: h, Bytes: st.Size()}
	}

	purpose := "release"
	if *qaFlag {
		purpose = "qa"
	}
	manifest := buildManifest{
		SchemaVersion: 2,
		Version:       appVer,
		Purpose:       purpose,
		Source: map[string]any{
			"commit": rev.Commit,
			"dirty":  rev.Dirty,
			"sha256": sourceHashes,
		},
		Toolchain: map[string]string{
			"go":   runtime.Version(),
			"node": strings.TrimSpace(nodeVer),
			"arch": runtime.GOARCH,
		},
		Tools: map[string]toolRecord{
			"innoSetup":            innoRec,
			"webview2Bootstrapper": wv2Rec,
		},
		Artifacts: artifacts,
	}
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	manifestPath := filepath.Join(destDir, base+"-build.json")
	if err := os.WriteFile(manifestPath, append(manifestBytes, '\n'), 0o644); err != nil {
		return err
	}

	exeInfo, _ := os.Stat(exePath)
	setupInfo, _ := os.Stat(setupPath)
	fmt.Printf("Built SpinShareBrowser.exe (%.2f MB)\n", float64(exeInfo.Size())/(1024*1024))
	fmt.Printf("Created %s (%.2f MB)\n", relPath(root, setupPath), float64(setupInfo.Size())/(1024*1024))
	fmt.Printf("Created %s\n", relPath(root, checksumPath))
	fmt.Printf("Created %s\n", relPath(root, sourceZipPath))
	fmt.Printf("Created %s\n", relPath(root, manifestPath))
	return nil
}

func generateSyso(root, appVer, outPath string) error {
	rs := winres.ResourceSet{}

	icoFile, err := os.Open(filepath.Join(root, "assets", "spinshare-browser.ico"))
	if err != nil {
		return err
	}
	defer icoFile.Close()
	icon, err := winres.LoadICO(icoFile)
	if err != nil {
		return fmt.Errorf("load ico: %w", err)
	}
	if err := rs.SetIcon(winres.ID(1), icon); err != nil {
		return fmt.Errorf("set icon ID 1: %w", err)
	}
	if err := rs.SetIcon(winres.ID(3), icon); err != nil {
		return fmt.Errorf("set icon ID 3: %w", err)
	}

	vi := version.Info{
		FileVersion:    parseVersion4(appVer),
		ProductVersion: parseVersion4(appVer),
	}
	vi.Set(0, version.FileDescription, appName)
	vi.Set(0, version.ProductName, appName)
	vi.Set(0, version.CompanyName, "Liu Yishou")
	vi.Set(0, version.OriginalFilename, "SpinShareBrowser.exe")
	vi.Set(0, version.InternalName, "SpinShareBrowser")
	vi.Set(0, version.FileVersion, appVer+".0")
	vi.Set(0, version.ProductVersion, appVer)
	vi.Set(0, version.LegalCopyright, "MIT License - Liu Yishou")
	rs.SetVersionInfo(vi)

	rs.SetManifest(winres.AppManifest{
		Identity: winres.AssemblyIdentity{
			Name:    "SpinShareBrowser",
			Version: parseVersion4(appVer),
		},
		Description:                  appName,
		Compatibility:                winres.Win10AndAbove,
		DPIAwareness:                 winres.DPIPerMonitorV2,
		ExecutionLevel:               winres.AsInvoker,
		UseCommonControlsV6:          true,
		LongPathAware:                true,
		HighResolutionScrollingAware: true,
	})

	f, err := os.Create(outPath)
	if err != nil {
		return err
	}
	defer f.Close()
	return rs.WriteObject(f, winres.ArchAMD64)
}

func parseVersion4(v string) [4]uint16 {
	var out [4]uint16
	parts := strings.Split(v, ".")
	for i := 0; i < len(parts) && i < 4; i++ {
		var n int
		_, _ = fmt.Sscanf(parts[i], "%d", &n)
		if n >= 0 && n <= 65535 {
			out[i] = uint16(n)
		}
	}
	return out
}

func assembleNotices(root, appVer string) ([]byte, error) {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "SpinShare Browser %s - Third-Party Notices\n\n", appVer)
	for _, rel := range []string{
		"licenses/third-party-notices.txt",
		"assets/README.md",
		"licenses/webview2-runtime-license.txt",
	} {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			return nil, fmt.Errorf("read notice %s: %w", rel, err)
		}
		fmt.Fprintf(&buf, "===== %s =====\n%s\n\n", rel, strings.ReplaceAll(string(data), "\r\n", "\n"))
	}
	return buf.Bytes(), nil
}

func writeProgramFilesIss(payloadDir, destPath string) error {
	var files []string
	err := filepath.WalkDir(payloadDir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(payloadDir, p)
		if err != nil {
			return err
		}
		files = append(files, filepath.FromSlash(rel))
		return nil
	})
	if err != nil {
		return err
	}
	sort.Strings(files)

	var sb strings.Builder
	sb.WriteString("procedure GetProgramFiles(var Files: TArrayOfString);\nbegin\n")
	fmt.Fprintf(&sb, "  SetArrayLength(Files, %d);\n", len(files))
	for i, f := range files {
		escaped := strings.ReplaceAll(f, "'", "''")
		fmt.Fprintf(&sb, "  Files[%d] := '%s';\n", i, escaped)
	}
	sb.WriteString("end;\n")
	return os.WriteFile(destPath, []byte(sb.String()), 0o644)
}

func writeSourceArchive(root, appVer, destZip string) (map[string]string, error) {
	// Prefer `git ls-files -z` so the public source archive strictly respects .gitignore
	// and never leaks local scratch directories (.agents/, .local/, .vscode/, tmp/, *.log, etc.).
	entries := map[string][]byte{}
	hashes := map[string]string{}

	if out, err := cmdOutput(root, "git", "ls-files", "-z"); err == nil && len(out) > 0 {
		for _, rawName := range strings.Split(out, "\x00") {
			if rawName == "" {
				continue
			}
			slash := filepath.ToSlash(rawName)
			if strings.HasSuffix(slash, ".syso") || strings.HasSuffix(slash, ".exe") {
				continue
			}
			full := filepath.Join(root, filepath.FromSlash(slash))
			info, statErr := os.Lstat(full)
			if statErr != nil || info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
				continue
			}
			data, readErr := os.ReadFile(full)
			if readErr != nil {
				return nil, readErr
			}
			entries[slash] = data
			sum := sha256.Sum256(data)
			hashes[slash] = hex.EncodeToString(sum[:])
		}
	} else {
		// Fallback for building from an unpacked source archive without .git metadata.
		skipDirs := map[string]bool{
			".git": true, ".qa": true, "build": true, "dist": true,
			"tmp": true, "output": true, "node_modules": true, ".venv": true,
			"__pycache__": true, ".vite": true, ".cache": true,
			".agents": true, ".impeccable": true, ".local": true,
			".trellis": true, ".zcode": true, ".vscode": true, ".idea": true,
		}
		err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			if rel == "." {
				return nil
			}
			slash := filepath.ToSlash(rel)
			if d.IsDir() {
				if skipDirs[d.Name()] || slash == "frontend/dist" {
					return filepath.SkipDir
				}
				return nil
			}
			low := strings.ToLower(d.Name())
			if strings.HasSuffix(low, ".syso") || strings.HasSuffix(low, ".exe") ||
				strings.HasSuffix(low, ".log") || strings.HasSuffix(low, ".pyc") ||
				strings.HasSuffix(low, ".pyo") || low == "thumbs.db" || low == "desktop.ini" || low == ".ds_store" {
				return nil
			}
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			entries[slash] = data
			sum := sha256.Sum256(data)
			hashes[slash] = hex.EncodeToString(sum[:])
			return nil
		})
		if err != nil {
			return nil, err
		}
	}

	// Ensure frontend/dist/.gitkeep is present so `go test ./...` works on an unpacked source archive.
	entries["frontend/dist/.gitkeep"] = []byte{}
	sumKeep := sha256.Sum256([]byte{})
	hashes["frontend/dist/.gitkeep"] = hex.EncodeToString(sumKeep[:])

	keys := make([]string, 0, len(entries))
	for k := range entries {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	f, err := os.Create(destZip)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	zw := zip.NewWriter(f)
	fixedTime := time.Date(deterministicYear, deterministicMonth, deterministicDay, 0, 0, 0, 0, time.UTC)
	for _, k := range keys {
		hdr := &zip.FileHeader{
			Name:     fmt.Sprintf("SpinShareBrowser-%s/%s", appVer, k),
			Method:   zip.Deflate,
			Modified: fixedTime,
		}
		hdr.SetMode(0o644)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(entries[k]); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return hashes, nil
}

func ensureBuildTools(root string) (string, string, error) {
	toolsDir := filepath.Join(root, "build", "tools")
	if err := os.MkdirAll(toolsDir, 0o755); err != nil {
		return "", "", err
	}

	isccPath := filepath.Join(toolsDir, "inno-"+innoVersion, "ISCC.exe")
	if _, err := os.Stat(isccPath); err != nil {
		setupPath, err := downloadTool(toolsDir, innoURL, "innosetup-"+innoVersion+"-x64.exe", innoSHA256)
		if err != nil {
			return "", "", err
		}
		if err := checkSignature(setupPath, "Pyrsys B.V."); err != nil {
			return "", "", err
		}
		fmt.Println("Extracting portable Inno Setup", innoVersion, "...")
		if err := runCmd(root, nil, setupPath,
			"/PORTABLE=1", "/VERYSILENT", "/SUPPRESSMSGBOXES", "/NORESTART",
			"/CURRENTUSER", "/NOICONS", "/TASKS=", "/DIR="+filepath.Dir(isccPath),
		); err != nil {
			return "", "", fmt.Errorf("extract Inno Setup: %w", err)
		}
	}
	if err := checkSignature(isccPath, "Pyrsys B.V."); err != nil {
		return "", "", err
	}

	bootstrapperPath, err := downloadTool(toolsDir, webview2URL, "MicrosoftEdgeWebview2Setup.exe", "")
	if err != nil {
		return "", "", err
	}
	if err := checkSignature(bootstrapperPath, "Microsoft Corporation"); err != nil {
		return "", "", err
	}

	return isccPath, bootstrapperPath, nil
}

func downloadTool(dir, url, fileName, expectedSHA string) (string, error) {
	target := filepath.Join(dir, fileName)
	if _, err := os.Stat(target); err != nil {
		fmt.Printf("Downloading %s...\n", fileName)
		client := &http.Client{Timeout: 90 * time.Second}
		resp, err := client.Get(url)
		if err != nil {
			return "", fmt.Errorf("download %s: %w", fileName, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return "", fmt.Errorf("download %s: HTTP %d", fileName, resp.StatusCode)
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxDownloadBytes+1))
		if err != nil {
			return "", err
		}
		if len(data) > maxDownloadBytes {
			return "", fmt.Errorf("download %s exceeds size limit", fileName)
		}
		tmp := target + ".download"
		if err := os.WriteFile(tmp, data, 0o644); err != nil {
			return "", err
		}
		if err := os.Rename(tmp, target); err != nil {
			_ = os.Remove(tmp)
			return "", err
		}
	}
	if expectedSHA != "" {
		actual, err := sha256File(target)
		if err != nil {
			return "", err
		}
		if !strings.EqualFold(actual, expectedSHA) {
			return "", fmt.Errorf("SHA-256 mismatch for %s: got %s", fileName, actual)
		}
	}
	return target, nil
}

func checkSignature(filePath, publisher string) error {
	escaped := strings.ReplaceAll(filePath, "'", "''")
	script := "$s=Get-AuthenticodeSignature -LiteralPath '" + escaped + "'; @{status=[string]$s.Status;subject=$s.SignerCertificate.Subject}|ConvertTo-Json -Compress"
	out, err := ps51Output(script)
	if err != nil {
		return fmt.Errorf("signature check failed for %s: %w", filepath.Base(filePath), err)
	}
	var parsed struct {
		Status  string `json:"status"`
		Subject string `json:"subject"`
	}
	clean := strings.TrimPrefix(strings.TrimSpace(out), "\ufeff")
	if err := json.Unmarshal([]byte(clean), &parsed); err != nil {
		return fmt.Errorf("parse signature output for %s: %w", filepath.Base(filePath), err)
	}
	if parsed.Status != "Valid" || !strings.Contains(parsed.Subject, publisher) {
		return fmt.Errorf("invalid Authenticode signature for %s (status=%s, subject=%s)", filepath.Base(filePath), parsed.Status, parsed.Subject)
	}
	return nil
}

func makeToolRecord(filePath string, ver *string) (toolRecord, error) {
	h, err := sha256File(filePath)
	if err != nil {
		return toolRecord{}, err
	}
	rec := toolRecord{
		File:    filepath.Base(filePath),
		Version: ver,
		SHA256:  h,
	}
	if strings.EqualFold(filepath.Ext(filePath), ".exe") {
		escaped := strings.ReplaceAll(filePath, "'", "''")
		out, err := ps51Output("(Get-Item -LiteralPath '" + escaped + "').VersionInfo.FileVersion")
		if err == nil {
			fv := strings.TrimSpace(out)
			if fv != "" {
				rec.FileVersion = &fv
				if rec.Version == nil {
					rec.Version = &fv
				}
			}
		}
	}
	return rec, nil
}

func ps51Output(script string) (string, error) {
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	ps51Modules := filepath.Join(sysRoot, "System32", "WindowsPowerShell", "v1.0", "Modules")
	env := make([]string, 0, len(os.Environ())+1)
	for _, kv := range os.Environ() {
		if strings.HasPrefix(strings.ToUpper(kv), "PSMODULEPATH=") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "PSModulePath="+ps51Modules)
	cmd.Env = env
	out, err := cmd.Output()
	return string(out), err
}

func resolveOutputDir(root, flagVal string, qa bool) (string, error) {
	rel := flagVal
	if rel == "" {
		if qa {
			rel = filepath.Join("build", "qa")
		} else {
			rel = "dist"
		}
	}
	full := rel
	if !filepath.IsAbs(full) {
		full = filepath.Join(root, full)
	}
	full = filepath.Clean(full)
	if !isSubPath(root, full) {
		return "", fmt.Errorf("output directory must stay inside project: %s", rel)
	}
	if qa {
		if !isSubPath(filepath.Join(root, "build", "qa"), full) && !isSubPath(filepath.Join(root, ".qa"), full) {
			return "", errors.New("QA output must stay inside build/qa or .qa")
		}
	} else {
		if !strings.EqualFold(full, filepath.Join(root, "dist")) {
			return "", errors.New("formal releases must write to dist (use --qa for alternate output)")
		}
	}
	return full, nil
}

func checkReleaseEligibility(root, destDir, appVer string, rev gitRevision) error {
	if rev.Commit == nil || rev.Dirty == nil || *rev.Dirty {
		return errors.New("formal release builds require a clean Git checkout; commit first or pass --qa")
	}
	base := fmt.Sprintf("SpinShareBrowser-%s", appVer)
	for _, name := range []string{
		base + "-windows-x64-setup.exe",
		base + "-windows-x64-setup.exe.sha256",
		base + "-source.zip",
		base + "-build.json",
	} {
		if _, err := os.Lstat(filepath.Join(destDir, name)); err == nil {
			return fmt.Errorf("refusing to overwrite existing release artifact %s (use --qa)", name)
		}
	}
	for _, tag := range []string{appVer, "v" + appVer} {
		if out, _ := cmdOutput(root, "git", "tag", "--list", tag); strings.TrimSpace(out) != "" {
			return fmt.Errorf("version %s already has local tag %s", appVer, tag)
		}
	}
	remoteTags, err := cmdOutput(root, "git", "ls-remote", "--tags", "origin", "refs/tags/"+appVer, "refs/tags/v"+appVer)
	if err != nil {
		return fmt.Errorf("could not verify origin tags (retry online or use --qa): %w", err)
	}
	if strings.TrimSpace(remoteTags) != "" {
		return fmt.Errorf("version %s already has a tag on origin", appVer)
	}
	return nil
}

func readGitRevision(root string, required bool) (gitRevision, error) {
	commit, err := cmdOutput(root, "git", "rev-parse", "HEAD")
	if err != nil {
		if required {
			return gitRevision{}, errors.New("formal release builds require Git metadata")
		}
		return gitRevision{}, nil
	}
	status, err := cmdOutput(root, "git", "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		if required {
			return gitRevision{}, err
		}
		return gitRevision{}, nil
	}
	c := strings.TrimSpace(commit)
	d := strings.TrimSpace(status) != ""
	return gitRevision{Commit: &c, Dirty: &d}, nil
}

func acquireBuildLock(root string) (func(), error) {
	lockPath := filepath.Join(root, "build", ".build.lock")
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		return nil, err
	}
	for attempt := 0; attempt < 2; attempt++ {
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_, _ = fmt.Fprintf(f, "%d", os.Getpid())
			_ = f.Close()
			return func() { _ = os.Remove(lockPath) }, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		if attempt == 0 && isStaleBuildLock(lockPath) {
			_ = os.Remove(lockPath)
			continue
		}
		return nil, errors.New("another build holds build/.build.lock")
	}
	return nil, errors.New("another build holds build/.build.lock")
}

func isStaleBuildLock(lockPath string) bool {
	raw, err := os.ReadFile(lockPath)
	if err != nil {
		return false
	}
	text := strings.TrimSpace(string(raw))
	if text == "" {
		// Brief grace period in case the lock creator just created the file and hasn't flushed PID yet.
		time.Sleep(50 * time.Millisecond)
		raw, err = os.ReadFile(lockPath)
		if err != nil {
			return false
		}
		text = strings.TrimSpace(string(raw))
	}
	pid, err := strconv.Atoi(text)
	if err != nil || pid <= 0 {
		return true
	}
	return !isProcessAlive(uint32(pid))
}

func isProcessAlive(pid uint32) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		// Access denied means the process exists under a higher/different privilege level.
		return errors.Is(err, windows.ERROR_ACCESS_DENIED)
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return true
	}
	const stillActive = 259
	return code == stillActive
}

func findRepoRoot() (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	cur := wd
	for {
		if _, err := os.Stat(filepath.Join(cur, "go.mod")); err == nil {
			return cur, nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", errors.New("could not locate repository root (go.mod)")
		}
		cur = parent
	}
}

func isSemVer(s string) bool {
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return false
	}
	for _, p := range parts {
		if p == "" {
			return false
		}
		for _, ch := range p {
			if ch < '0' || ch > '9' {
				return false
			}
		}
	}
	return true
}

func isSubPath(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel == "." || (!strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel))
}

func relPath(root, p string) string {
	r, err := filepath.Rel(root, p)
	if err != nil {
		return p
	}
	return filepath.ToSlash(r)
}

func sha256File(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func runCmd(dir string, env []string, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	if env != nil {
		cmd.Env = env
	}
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func cmdOutput(dir string, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	out, err := cmd.Output()
	return string(out), err
}

func strPtr(s string) *string { return &s }
