package main

import (
	"embed"
	"flag"
	"io/fs"
	"os"

	"github.com/a3ho/SpinShareBrowser/internal/app"
	"github.com/a3ho/SpinShareBrowser/internal/loginhelper"
	"github.com/a3ho/SpinShareBrowser/internal/maintenance"
	"github.com/a3ho/SpinShareBrowser/internal/version"
)

//go:embed VERSION
var embeddedVersion string

//go:embed assets/spinshare-browser.ico
var embeddedIconICO []byte

//go:embed assets/spinshare-browser-favicon.png
var embeddedIconPNG []byte

//go:embed all:frontend/dist
var embeddedFrontend embed.FS

func main() {
	version.Init(embeddedVersion)

	var (
		stateDir        string
		installDir      string
		language        string
		maintenanceMode string
		parentPID       uint
		noBrowser       bool
		isLoginHelper   bool
	)
	flag.StringVar(&stateDir, "state-dir", "", "Override application state directory")
	flag.StringVar(&installDir, "install-dir", "", "Installation directory (used by --maintenance)")
	flag.StringVar(&language, "language", "en", "Installer language (used by --maintenance)")
	flag.StringVar(&maintenanceMode, "maintenance", "", "Maintenance mode: prepare | prepare-uninstall | cleanup")
	flag.UintVar(&parentPID, "parent-pid", 0, "Parent installer PID to watch during maintenance")
	flag.BoolVar(&noBrowser, "no-browser", false, "Run headless control service without opening GUI window")
	flag.BoolVar(&isLoginHelper, "login-helper", false, "Run isolated SpinShare sign-in WebView2 helper window")
	flag.Parse()

	if maintenanceMode != "" {
		os.Exit(maintenance.Run(maintenance.Options{
			Mode:       maintenanceMode,
			StateDir:   stateDir,
			InstallDir: installDir,
			Language:   language,
			ParentPID:  uint32(parentPID),
		}))
	}

	if isLoginHelper {
		os.Exit(loginhelper.Run(stateDir, language))
	}

	subFS, err := fs.Sub(embeddedFrontend, "frontend/dist")
	if err != nil {
		os.Exit(1)
	}

	os.Exit(app.Run(app.RunOptions{
		StateDir:   stateDir,
		NoBrowser:  noBrowser,
		FrontendFS: subFS,
		IconICO:    embeddedIconICO,
		IconPNG:    embeddedIconPNG,
	}))
}
