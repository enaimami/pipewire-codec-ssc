// ssc-helper: a small desktop app that installs, diagnoses and repairs pipewire-codec-ssc.
// Run it with sudo: installing needs root, while audio-session commands are run as the
// user who invoked sudo.
package main

import (
	"fmt"
	"os"
	"strings"
	"sync"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

type ui struct {
	app fyne.App
	win fyne.Window

	mu    sync.Mutex
	st    *state
	busy  bool
	logSB strings.Builder

	header     *widget.Label
	statusBox  *fyne.Container
	cardsBox   *fyne.Container
	logGrid    *widget.TextGrid
	logScroll  *container.Scroll
	report     *widget.Entry
	actionBtns []*widget.Button // disabled while a task runs
	needsRoot  []*widget.Button // disabled when not root
	tabs       *container.AppTabs
}

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "--version" || os.Args[1] == "-v") {
		fmt.Println("ssc-helper", version)
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "--report" {
		// Text-only diagnostics, for systems where the window cannot open.
		fmt.Print(buildReport(collectState()))
		return
	}
	// Text-mode actions: same code paths as the buttons, for SSH sessions or a broken GUI.
	textActions := map[string]func(Logger, *state) error{
		"--install": install, "--rebuild": rebuild, "--uninstall": uninstall, "--install-deps": installDeps,
	}
	if len(os.Args) > 1 {
		if act, ok := textActions[os.Args[1]]; ok {
			st := collectState()
			if !isRoot() || st.User == nil {
				fmt.Fprintln(os.Stderr, "run it with sudo from your user account: sudo", os.Args[0], os.Args[1])
				os.Exit(1)
			}
			if err := act(func(l string) { fmt.Println(l) }, st); err != nil {
				fmt.Fprintln(os.Stderr, "FAILED:", err)
				os.Exit(1)
			}
			fmt.Println("Done.")
			return
		}
		if os.Args[1] == "--help" || os.Args[1] == "-h" {
			fmt.Println("usage: sudo ssc-helper [--install|--rebuild|--uninstall|--install-deps|--report|--version]")
			fmt.Println("Without arguments it opens the window.")
			return
		}
	}
	if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		fmt.Fprintln(os.Stderr, "ssc-helper needs a graphical session. If you used sudo, try: sudo -E", os.Args[0])
		fmt.Fprintln(os.Stderr, "For text diagnostics without a window, run:", os.Args[0], "--report")
		os.Exit(1)
	}

	// sudo drops XDG_RUNTIME_DIR; the GUI toolkit wants a private one for root.
	if isRoot() && os.Getenv("XDG_RUNTIME_DIR") == "" {
		if d, err := os.MkdirTemp("", "ssc-helper-xdg-"); err == nil {
			os.Chmod(d, 0o700)
			os.Setenv("XDG_RUNTIME_DIR", d)
			defer os.RemoveAll(d)
		}
	}

	u := &ui{app: app.NewWithID("io.github.enaimami.ssc-helper")}
	u.win = u.app.NewWindow("SSC Helper " + version)
	u.win.Resize(fyne.NewSize(780, 580))
	u.build()
	u.refresh()
	u.win.ShowAndRun()
}

func (u *ui) build() {
	u.header = widget.NewLabel("")
	u.header.Wrapping = fyne.TextWrapWord

	// Status tab
	u.statusBox = container.NewVBox()
	refresh := u.button("Refresh", theme.ViewRefreshIcon(), false, func() { u.refresh() })
	statusTab := container.NewBorder(nil, container.NewHBox(layout.NewSpacer(), refresh), nil, nil,
		container.NewVScroll(u.statusBox))

	// Install tab
	u.logGrid = widget.NewTextGrid()
	u.logScroll = container.NewScroll(u.logGrid)
	installBtn := u.button("Install / Update", theme.DownloadIcon(), true, func() {
		u.run("Install", func(log Logger, st *state) error { return install(log, st) })
	})
	installBtn.Importance = widget.HighImportance
	rebuildBtn := u.button("Rebuild for this PipeWire", theme.ViewRefreshIcon(), true, func() {
		u.run("Rebuild", func(log Logger, st *state) error { return rebuild(log, st) })
	})
	depsBtn := u.button("Install build dependencies", theme.ContentAddIcon(), true, func() {
		u.run("Install dependencies", func(log Logger, st *state) error { return installDeps(log, st) })
	})
	removeBtn := u.button("Uninstall", theme.DeleteIcon(), true, func() {
		dialog.ShowConfirm("Uninstall SSC", "Remove the SSC codec? Headphones fall back to AAC/SBC.", func(ok bool) {
			if ok {
				u.run("Uninstall", func(log Logger, st *state) error { return uninstall(log, st) })
			}
		}, u.win)
	})
	removeBtn.Importance = widget.DangerImportance
	installTab := container.NewBorder(
		container.NewVBox(
			widget.NewLabel("Builds the codec for your PipeWire and installs a hook that rebuilds it after every upgrade."),
			container.NewGridWithColumns(2, installBtn, rebuildBtn, depsBtn, removeBtn),
			widget.NewSeparator(),
		), nil, nil, nil, u.logScroll)

	// Headphones tab
	u.cardsBox = container.NewVBox()
	restartWP := u.button("Restart WirePlumber", theme.MediaReplayIcon(), false, func() {
		u.run("Restart WirePlumber", func(log Logger, st *state) error { return restartWirePlumber(log, st.User) })
	})
	refresh2 := u.button("Refresh", theme.ViewRefreshIcon(), false, func() { u.refresh() })
	cardsTab := container.NewBorder(
		widget.NewLabel("Connected Bluetooth headphones. Connect or pair them in your desktop's Bluetooth settings first."),
		container.NewHBox(restartWP, layout.NewSpacer(), refresh2), nil, nil,
		container.NewVScroll(u.cardsBox))

	// Feedback tab
	u.report = widget.NewMultiLineEntry()
	u.report.TextStyle = fyne.TextStyle{Monospace: true}
	u.report.Wrapping = fyne.TextWrapOff
	copyBtn := u.button("Copy report", theme.ContentCopyIcon(), false, func() {
		u.app.Clipboard().SetContent(u.report.Text)
		dialog.ShowInformation("Copied", "The report is on the clipboard.", u.win)
	})
	issueBtn := u.button("Open a GitHub issue", theme.MailSendIcon(), false, func() {
		u.app.Clipboard().SetContent(u.report.Text)
		u.openURL(issueURL(u.report.Text))
	})
	feedbackTab := container.NewBorder(
		widget.NewLabel("Diagnostics for a bug report. Bluetooth addresses, user name and home paths are masked. "+
			"Review and edit it before sending; nothing is sent automatically."),
		container.NewHBox(layout.NewSpacer(), copyBtn, issueBtn), nil, nil, u.report)

	u.tabs = container.NewAppTabs(
		container.NewTabItemWithIcon("Status", theme.InfoIcon(), statusTab),
		container.NewTabItemWithIcon("Install", theme.DownloadIcon(), installTab),
		container.NewTabItemWithIcon("Headphones", theme.VolumeUpIcon(), cardsTab),
		container.NewTabItemWithIcon("Feedback", theme.MailComposeIcon(), feedbackTab),
	)
	u.win.SetContent(container.NewBorder(container.NewPadded(u.header), nil, nil, nil, u.tabs))
}

// button creates a button that is disabled while a task runs (and when not root, if needsRoot).
func (u *ui) button(label string, icon fyne.Resource, needsRoot bool, f func()) *widget.Button {
	b := widget.NewButtonWithIcon(label, icon, f)
	u.actionBtns = append(u.actionBtns, b)
	if needsRoot {
		u.needsRoot = append(u.needsRoot, b)
	}
	return b
}

func (u *ui) setBusy(busy bool) {
	u.busy = busy
	for _, b := range u.actionBtns {
		if busy {
			b.Disable()
		} else {
			b.Enable()
		}
	}
	if !busy && !isRoot() {
		for _, b := range u.needsRoot {
			b.Disable()
		}
	}
}

func (u *ui) appendLog(line string) {
	fyne.Do(func() {
		u.logSB.WriteString(line)
		u.logSB.WriteByte('\n')
		u.logGrid.SetText(u.logSB.String())
		u.logScroll.ScrollToBottom()
	})
}

// run executes a task in the background with live log output, then refreshes the state.
func (u *ui) run(name string, task func(Logger, *state) error) {
	if u.busy {
		return
	}
	u.mu.Lock()
	st := u.st
	u.mu.Unlock()
	if st == nil || st.User == nil {
		dialog.ShowError(fmt.Errorf("no desktop user session found; start the helper with sudo from your account"), u.win)
		return
	}
	u.setBusy(true)
	u.tabs.SelectIndex(1)
	u.appendLog("\n=== " + name + " ===")
	go func() {
		err := task(u.appendLog, st)
		fyne.Do(func() {
			if err != nil {
				u.appendLog("FAILED: " + err.Error())
				dialog.ShowError(fmt.Errorf("%s failed: %v\n\nThe Status and Feedback tabs can help.", name, err), u.win)
			} else {
				u.appendLog("Done.")
			}
			u.setBusy(false)
		})
		u.refresh()
	}()
}

// refresh collects the system state in the background and redraws status and headphone views.
func (u *ui) refresh() {
	go func() {
		st := collectState()
		u.mu.Lock()
		u.st = st
		u.mu.Unlock()
		report := buildReport(st)
		fyne.Do(func() {
			u.renderHeader(st)
			u.renderStatus(st)
			u.renderCards(st)
			u.report.SetText(report)
			u.setBusy(u.busy)
		})
	}()
}

func (u *ui) renderHeader(st *state) {
	who := "running as root"
	if !isRoot() {
		who = "NOT root: install/remove disabled, restart with sudo"
	}
	if st.User != nil {
		who += ", audio session of " + st.User.Name
	}
	pw := st.PWVersion
	if pw == "" {
		pw = "not found"
	}
	u.header.SetText(fmt.Sprintf("Samsung Seamless Codec (SSC) for PipeWire  ·  %s  ·  PipeWire %s  ·  %s",
		st.Distro.Pretty, pw, who))
}

func levelIcon(l level) fyne.Resource {
	switch l {
	case levelOK:
		return theme.ConfirmIcon()
	case levelWarn:
		return theme.WarningIcon()
	case levelError:
		return theme.ErrorIcon()
	}
	return theme.InfoIcon()
}

func (u *ui) renderStatus(st *state) {
	u.statusBox.RemoveAll()
	for _, f := range st.Findings {
		title := widget.NewLabelWithStyle(f.Title, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
		title.Wrapping = fyne.TextWrapWord
		body := container.NewVBox(title)
		if f.Detail != "" {
			d := widget.NewLabel(f.Detail)
			d.Wrapping = fyne.TextWrapWord
			body.Add(d)
		}
		var fix fyne.CanvasObject = layout.NewSpacer()
		if b := u.fixButton(f.Fix); b != nil {
			fix = b
		}
		u.statusBox.Add(container.NewBorder(nil, nil, widget.NewIcon(levelIcon(f.Level)), fix, body))
		u.statusBox.Add(widget.NewSeparator())
	}
}

func (u *ui) fixButton(k fixKind) *widget.Button {
	var b *widget.Button
	switch k {
	case fixInstallDeps:
		b = widget.NewButton("Install them", func() {
			u.run("Install dependencies", func(log Logger, st *state) error { return installDeps(log, st) })
		})
	case fixInstall:
		b = widget.NewButton("Install", func() {
			u.run("Install", func(log Logger, st *state) error { return install(log, st) })
		})
	case fixRebuild:
		b = widget.NewButton("Rebuild", func() {
			u.run("Rebuild", func(log Logger, st *state) error { return rebuild(log, st) })
		})
	case fixRestartWP:
		b = widget.NewButton("Restart WirePlumber", func() {
			u.run("Restart WirePlumber", func(log Logger, st *state) error { return restartWirePlumber(log, st.User) })
		})
		return u.track(b, false)
	case fixCleanupDevOverride:
		b = widget.NewButton("Remove them", func() {
			u.run("Remove old setup", func(log Logger, st *state) error { return cleanupDevOverrides(log, st) })
		})
	default:
		return nil
	}
	return u.track(b, true)
}

func (u *ui) track(b *widget.Button, needsRoot bool) *widget.Button {
	u.actionBtns = append(u.actionBtns, b)
	if needsRoot {
		u.needsRoot = append(u.needsRoot, b)
	}
	return b
}

func (u *ui) renderCards(st *state) {
	u.cardsBox.RemoveAll()
	if len(st.Cards) == 0 {
		u.cardsBox.Add(widget.NewLabel("No Bluetooth headphones connected."))
		return
	}
	for _, c := range st.Cards {
		c := c
		status := "Active profile: " + c.Active
		switch {
		case !c.HasA2DP:
			status += "  ·  music profiles missing, reconnect"
		case !c.HasSSC:
			status += "  ·  SSC not offered by this device"
		}
		name := widget.NewLabelWithStyle(c.Description, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
		useSSC := u.track(widget.NewButton("Use SSC", func() {
			u.run("Switch to SSC", func(log Logger, st *state) error { return setSSC(log, st.User, c) })
		}), false)
		if !c.HasSSC || c.Active == "a2dp-sink-ssc" {
			useSSC.Disable()
		}
		rec := u.track(widget.NewButton("Reconnect", func() {
			u.run("Reconnect "+c.Description, func(log Logger, st *state) error { return reconnect(log, st.User, c) })
		}), false)
		u.cardsBox.Add(container.NewBorder(nil, nil, widget.NewIcon(theme.VolumeUpIcon()),
			container.NewHBox(useSSC, rec), container.NewVBox(name, widget.NewLabel(status))))
		u.cardsBox.Add(widget.NewSeparator())
	}
}

// openURL opens a link in the desktop user's browser (never as root).
func (u *ui) openURL(link string) {
	u.mu.Lock()
	st := u.st
	u.mu.Unlock()
	if st == nil || st.User == nil {
		return
	}
	go st.User.stream(func(string) {}, cmdSpec{args: []string{"xdg-open", link}, asUser: true})
}
