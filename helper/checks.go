package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	pluginName  = "libspa-codec-bluez5-lc3plus.so"
	pkgName     = "pipewire-codec-ssc"
	rebuildPath = "/usr/lib/pipewire-codec-ssc/rebuild"
	repoURL     = "https://github.com/enaimami/pipewire-codec-ssc"
)

type level int

const (
	levelOK level = iota
	levelInfo
	levelWarn
	levelError
)

// fixKind names an action the UI can offer next to a finding.
type fixKind int

const (
	fixNone fixKind = iota
	fixInstallDeps
	fixInstall
	fixRebuild
	fixRestartWP
	fixCleanupDevOverride
)

type finding struct {
	Level  level
	Title  string
	Detail string
	Fix    fixKind
}

// card is a Bluetooth audio device as seen by PipeWire.
type card struct {
	Name, Description, Address, Active string
	HasSSC, HasA2DP                    bool
}

// state is one snapshot of everything the helper knows about the system.
type state struct {
	Distro        distro
	User          *sessionUser
	UserErr       error
	PWVersion     string
	Bluez5Dir     string
	PluginFile    string
	PluginOwner   string // package owning the plugin file, "" if none
	PackageInst   bool   // native package (Arch) or install.sh layout present
	RebuildScript bool
	PluginLoaded  bool
	ABIMismatch   bool
	MissingDeps   []string
	DevOverrides  []string // leftover SPA_PLUGIN_DIR overrides from manual setups
	Cards         []card
	Findings      []finding
}

func (s *state) installed() bool { return s.RebuildScript }

func collectState() *state {
	st := &state{Distro: detectDistro()}
	st.User, st.UserErr = detectSessionUser()
	u := st.User
	if u == nil {
		u = &sessionUser{}
	}

	// PipeWire
	if v, err := u.output(false, "pipewire", "--version"); err == nil {
		if m := regexp.MustCompile(`Linked with libpipewire ([0-9.]+)`).FindStringSubmatch(v); m != nil {
			st.PWVersion = m[1]
		}
	}
	st.Bluez5Dir = findBluez5Dir()
	if st.Bluez5Dir != "" {
		p := filepath.Join(st.Bluez5Dir, pluginName)
		if fileExists(p) {
			st.PluginFile = p
			st.PluginOwner = fileOwner(u, st.Distro.Family, p)
		}
	}
	st.RebuildScript = fileExists(rebuildPath)
	if st.Distro.Family == distroArch {
		_, err := u.output(false, "pacman", "-Q", pkgName)
		st.PackageInst = err == nil
	} else {
		st.PackageInst = st.RebuildScript
	}

	// Build dependencies (only matter for installing / rebuilding)
	need := map[string]bool{
		"C compiler (cc)":      have("cc"),
		"curl":                 have("curl"),
		"PipeWire SPA headers": fileExists("/usr/include/spa-0.2/spa/utils/defs.h"),
		"BlueZ headers":        fileExists("/usr/include/bluetooth/bluetooth.h"),
	}
	if st.Distro.Family == distroArch {
		need["git"] = have("git")
		need["makepkg (base-devel)"] = have("makepkg")
	}
	for k, ok := range need {
		if !ok {
			st.MissingDeps = append(st.MissingDeps, k)
		}
	}

	// WirePlumber: is the plugin mapped into the process? Any ABI complaint in the log?
	if st.User != nil {
		if pid, err := u.output(true, "systemctl", "--user", "show", "-p", "MainPID", "--value", "wireplumber"); err == nil && pid != "" && pid != "0" {
			if maps, err := os.ReadFile("/proc/" + pid + "/maps"); err == nil {
				st.PluginLoaded = strings.Contains(string(maps), pluginName)
			}
		}
		if log, err := u.output(true, "journalctl", "--user", "-u", "wireplumber", "-b", "--no-pager", "-q", "-n", "400"); err == nil {
			// codec-loader.c: "codec plugin %s has incompatible ABI version (%d != %d)"
			st.ABIMismatch = strings.Contains(log, "media.lc3plus has incompatible ABI")
		}
		for _, svc := range []string{"pipewire", "wireplumber"} {
			p := filepath.Join(st.User.Home, ".config/systemd/user", svc+".service.d/ssc.conf")
			if fileExists(p) {
				st.DevOverrides = append(st.DevOverrides, p)
			}
		}
		st.Cards = listCards(u)
	}

	st.Findings = analyze(st)
	return st
}

func fileOwner(u *sessionUser, f distroFamily, path string) string {
	switch {
	case have("pacman"):
		out, err := u.output(false, "pacman", "-Qqo", path)
		if err == nil {
			return out
		}
	case have("dpkg-query"):
		out, err := u.output(false, "dpkg-query", "-S", path)
		if err == nil {
			o, _, _ := strings.Cut(out, ":")
			return o
		}
	case have("rpm"):
		out, err := u.output(false, "rpm", "-qf", "--qf", "%{NAME}", path)
		if err == nil {
			return out
		}
	}
	return ""
}

func listCards(u *sessionUser) []card {
	out, err := u.output(true, "pactl", "-f", "json", "list", "cards")
	if err != nil {
		return nil
	}
	var raw []struct {
		Name          string            `json:"name"`
		ActiveProfile string            `json:"active_profile"`
		Properties    map[string]string `json:"properties"`
		Profiles      map[string]any    `json:"profiles"`
	}
	if json.Unmarshal([]byte(out), &raw) != nil {
		return nil
	}
	var cards []card
	for _, r := range raw {
		if !strings.HasPrefix(r.Name, "bluez_card.") {
			continue
		}
		c := card{
			Name: r.Name, Active: r.ActiveProfile,
			Description: r.Properties["device.description"],
			Address:     r.Properties["api.bluez5.address"],
		}
		for p := range r.Profiles {
			if p == "a2dp-sink-ssc" {
				c.HasSSC = true
			}
			if strings.HasPrefix(p, "a2dp-sink") {
				c.HasA2DP = true
			}
		}
		cards = append(cards, c)
	}
	return cards
}

// analyze turns the raw state into findings, most important first.
func analyze(st *state) []finding {
	var f []finding
	add := func(l level, title, detail string, fix fixKind) {
		f = append(f, finding{l, title, detail, fix})
	}

	if st.UserErr != nil {
		add(levelError, "No desktop user", st.UserErr.Error(), fixNone)
	}
	if !isRoot() {
		add(levelWarn, "Not running as root",
			"Installing, removing and rebuilding need root. Close this window and start it with: sudo "+os.Args[0], fixNone)
	}
	if st.PWVersion == "" {
		add(levelError, "PipeWire not found",
			"The 'pipewire' command is missing. This codec needs PipeWire as the sound server.", fixNone)
	} else {
		add(levelOK, "PipeWire "+st.PWVersion, "", fixNone)
	}
	if st.Bluez5Dir == "" {
		hint := "Install PipeWire's Bluetooth support"
		if st.Distro.Family == distroDebian {
			hint += " (package libspa-0.2-bluetooth)"
		}
		add(levelError, "PipeWire Bluetooth plugin not found", hint+".", fixNone)
	}
	if st.PluginOwner != "" && st.PluginOwner != pkgName {
		add(levelError, "Plugin slot is taken",
			st.PluginFile+" belongs to the package '"+st.PluginOwner+"' (a real LC3plus build). "+
				"The SSC plugin uses this slot, so it cannot be installed alongside it.", fixNone)
	}
	if len(st.MissingDeps) > 0 {
		add(levelWarn, "Missing build dependencies",
			strings.Join(st.MissingDeps, ", ")+". They are needed to build the plugin.", fixInstallDeps)
	}
	if len(st.DevOverrides) > 0 {
		add(levelWarn, "Old manual setup found",
			"These files load plugins from a private directory and can hide the installed plugin:\n"+
				strings.Join(st.DevOverrides, "\n"), fixCleanupDevOverride)
	}

	switch {
	case !st.installed() && st.PluginFile == "":
		add(levelInfo, "SSC is not installed", "Use the Install tab.", fixInstall)
	case st.installed() && st.PluginFile == "":
		add(levelError, "Installed, but the plugin was not built",
			"The sources are installed but the plugin file is missing, usually because the build "+
				"had no network or a dependency was missing.", fixRebuild)
	case st.ABIMismatch:
		add(levelError, "Plugin does not match this PipeWire version",
			"WirePlumber rejected the plugin (incompatible ABI). Rebuild it for PipeWire "+st.PWVersion+".", fixRebuild)
	case st.PluginFile != "" && !st.PluginLoaded:
		add(levelWarn, "Plugin installed but not loaded",
			"WirePlumber has not picked it up yet. Restart it (Bluetooth audio drops for a moment).", fixRestartWP)
	case st.PluginLoaded:
		add(levelOK, "SSC plugin loaded", st.PluginFile, fixNone)
	}

	for _, c := range st.Cards {
		name := c.Description
		switch {
		case !c.HasA2DP:
			add(levelWarn, name+": no music profiles",
				"Only the call (HFP) connection is up. This happens after audio services restart. "+
					"Reconnect it in the Headphones tab.", fixNone)
		case c.HasSSC && c.Active != "a2dp-sink-ssc":
			add(levelInfo, name+": supports SSC but uses "+c.Active,
				"Switch it to SSC in the Headphones tab.", fixNone)
		case c.HasSSC:
			add(levelOK, name+": playing with SSC", "", fixNone)
		case st.PluginLoaded:
			add(levelInfo, name+": does not offer SSC", "These headphones do not advertise the SSC codec.", fixNone)
		}
	}
	return f
}
