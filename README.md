# SpinShare Browser

**English** | [简体中文](README.zh-CN.md)

A third-party Windows desktop app for browsing, previewing, installing, and managing custom [SpinShare](https://spinsha.re/) charts for *Spin Rhythm XD*.

![Browse and manage local SpinShare charts](docs/images/overview-en.png)

## Version 3.0.1

Screenshots show the current interface with isolated example data.

- Rebuilt as a lightweight, fast native Windows app with no `.NET Framework` requirement and a much smaller download.
- Seamlessly upgrades existing `2.x` installations while keeping your settings and locally installed charts intact.
- Adds focused in-app SpinShare sign-in with optional stay-signed-in auto-renewal, proactive notification badges, smooth stepless player sliders, and distraction-free global keyboard controls.

[Read the changelog](CHANGELOG.md)

> Only the latest stable release is retained, maintained, and supported. Older releases, downloads, and version tags are removed after a new release is verified and published. Always download the latest release.

## Features

- Filter by difficulty, difficulty rating range, and upload date.
- Search filtered charts by title, subtitle, artist, or charter / uploader.
- Combine multiple tag filters with live result counts and quick tag clicks on any card.
- Filter by local installation status (all, installed, local files differ, or not installed) and sort by upload date, rating, views, downloads, or title.
- Preview full chart songs in one global top-bar player with stepless volume and seek sliders, volume memory, and global keyboard shortcuts.
- Install, reinstall, auto-update unmodified charts, and remove verified local charts directly from the app.
- Optional in-app SpinShare sign-in with stay-signed-in support for managing playlists, one-click playlist sync to the game, reading and posting reviews, proactive unread notifications, viewing user profiles, and uploading or deleting your own charts.
- Synchronized English and Simplified Chinese interface.

## Install

**[Download for Windows](https://github.com/a3ho/SpinShareBrowser/releases/latest)**

1. On the release page, download `SpinShareBrowser-3.0.1-windows-x64-setup.exe` under **Assets**. Source archives are for building the app.
2. Run the installer and follow Setup. It installs for your Windows account, adds a Start Menu entry, and offers a desktop shortcut.

Requires **Windows 10 version 1903 or later, or Windows 11 (x64)**. No `.NET Framework` or Python installation is required.

The installer is not code-signed, so Windows may show an unknown-publisher or SmartScreen warning. Download it only from this repository's latest Release and verify it with the provided `.sha256` file.

Setup reuses an existing **Microsoft Edge WebView2 Runtime 123.0.2420.47 or later**. If the runtime is missing or older, the bundled Microsoft bootstrapper downloads and installs it. A failed download can be retried in Setup; for offline installation, install Microsoft's [Evergreen Standalone Runtime](https://learn.microsoft.com/en-us/microsoft-edge/webview2/concepts/distribution) first. Browsing SpinShare requires internet access. WebView2 includes Microsoft Defender SmartScreen; see [Microsoft's privacy statement](https://aka.ms/privacy).

## Use

### Browse and find charts

1. Choose difficulties, rating range, and upload date, then select **Apply**.
2. Narrow results with keyword search, tags, installation status, and sorting.
3. Move through pages or choose **Unlimited** to load more charts as you scroll.

Select **Add tag** to combine tags, or select a tag directly on a chart card. **Reset** returns to the default browsing criteria.

Song titles, subtitles, artists, and charter names are searched locally. Uploader accounts are looked up online on demand. If that lookup fails, local matches remain visible and you can retry.

### Play songs

Hover over a chart cover and select the play button. The global player in the top bar shows the current song and lets you pause, resume, adjust volume, or drag the progress bar.

Some charts use official game audio. To preview them, keep *Spin Rhythm XD* and any required DLC installed through Steam.

Once a song is loaded, press **Space** to pause or resume, and **Left** / **Right** to seek by five seconds. Shortcuts are disabled while typing or when a dialog is open.

### Read notes and reviews

Short author notes appear directly on the chart card; select a longer note to expand the full text.

Select the review count to view or post reviews in an anchored panel. Turn on **Expand all reviews** to display reviews across the list.

### Download, install, auto-update, and delete

Select **Download and install** on a chart card. The first time, confirm your *Spin Rhythm XD* custom chart folder or select **Change directory**.

- **Installed** marks charts matching the listed version. Select **Install again** to replace a chart with the listed version.
- **Local files differ** means the local chart differs from the listed version and may include your own edits. Installing again replaces those local edits; one-click **Delete** is available only for exact matches.
- **Automatically update installed charts** (in **Settings**) keeps unmodified charts installed by SpinShare Browser up to date automatically without overwriting locally modified charts.
- **Delete** removes that chart's custom chart, cover, and audio files immediately without touching other charts or Steam DLC files.

To update SpinShare Browser, run the latest installer. If downloads or installations are active, let them finish and select **Retry**, or select **Cancel** to exit Setup without changing your installation.

### SpinShare account, playlists, profiles, and uploads

Sign in on first launch (or choose **Not now** and sign in later from the top bar, reviews, or **Settings**) to unlock account features directly inside the app. Enable **Keep me signed in** to stay signed in automatically across restarts, or fall back to the web sign-in window when needed. Credentials and session data are stored encrypted on this PC only and removed on sign-out or uninstall; browsing and installing work without signing in.

- **Playlists**: save charts to playlists from any card, view a playlist in a floating chart browser without losing your current filters, or sync missing charts in a playlist to the game in one click.
- **User profiles**: select any charter name or review author to browse their charts, playlists, reviews, and SpinPlays.
- **Notifications & uploads**: see unread notification counts automatically in the top bar, upload `.zip` chart backups, and manage your own charts.

### Background running and settings

Chart data is synced locally and refreshed automatically in the background when needed; manual **Sync chart library** is available whenever you want to refresh immediately.

When closing the window, choose whether to quit or minimize to the system tray. Language, close behavior, install folder, automatic chart updates, and account sign-in are all managed in **Settings**.

## Upgrade and uninstall

Running Setup over an existing installation updates SpinShare Browser in place while keeping your settings and locally installed charts untouched. Uninstall through **Windows Settings → Apps** or **Control Panel → Programs and Features**. Uninstalling removes the app, its settings, cache, and local session data while keeping your charts and the shared WebView2 Runtime.

The default installation folder is `%LOCALAPPDATA%\Programs\SpinShareBrowser`; settings and embedded browser data live in `%LOCALAPPDATA%\SpinShareBrowser`. Charts remain in your selected game folder.

## License

Original code is licensed under [MIT](LICENSE). Third-party components and artwork retain their own licenses; see [third-party notices](licenses/) and [artwork attribution](assets/README.md).

[Build from source](docs/build.md)

<sub>Developed by Liu Yishou</sub>
