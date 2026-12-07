package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"time"
)

// Logger receives one line of command output or status text at a time.
type Logger func(line string)

// sessionUser is the desktop user whose audio session we manage. The helper runs as root
// (via sudo), but PipeWire, WirePlumber and pactl live in the user's session.
type sessionUser struct {
	Name    string
	UID     string
	GID     string
	Home    string
	Runtime string // XDG_RUNTIME_DIR
}

func isRoot() bool { return os.Geteuid() == 0 }

// detectSessionUser returns the user who invoked sudo, or the current user when not root.
func detectSessionUser() (*sessionUser, error) {
	name := os.Getenv("SUDO_USER")
	if !isRoot() || name == "" || name == "root" {
		u, err := user.Current()
		if err != nil {
			return nil, err
		}
		if isRoot() {
			// Logged in as real root: no desktop user to act for.
			return nil, fmt.Errorf("run with sudo from your normal user account, not as root")
		}
		name = u.Username
	}
	u, err := user.Lookup(name)
	if err != nil {
		return nil, err
	}
	return &sessionUser{
		Name: u.Username, UID: u.Uid, GID: u.Gid, Home: u.HomeDir,
		Runtime: "/run/user/" + u.Uid,
	}, nil
}

// userEnv is the environment needed to talk to the user's systemd/PipeWire/D-Bus session.
func (s *sessionUser) userEnv() []string {
	env := []string{
		"HOME=" + s.Home,
		"USER=" + s.Name,
		"LOGNAME=" + s.Name,
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin",
		"XDG_RUNTIME_DIR=" + s.Runtime,
		"DBUS_SESSION_BUS_ADDRESS=unix:path=" + s.Runtime + "/bus",
		"LANG=C.UTF-8",
	}
	for _, k := range []string{"DISPLAY", "WAYLAND_DISPLAY", "XAUTHORITY"} {
		if v := os.Getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// cmdSpec describes one command; asUser runs it in the desktop user's session.
type cmdSpec struct {
	args   []string
	asUser bool
	dir    string
}

func (s *sessionUser) build(ctx context.Context, c cmdSpec) *exec.Cmd {
	args := c.args
	var cmd *exec.Cmd
	if c.asUser && isRoot() {
		// runuser keeps it simple: drop to the user, pass the session environment.
		full := append([]string{"-u", s.Name, "--", "env"}, append(s.userEnv(), args...)...)
		cmd = exec.CommandContext(ctx, "runuser", full...)
	} else {
		cmd = exec.CommandContext(ctx, args[0], args[1:]...)
		if c.asUser {
			cmd.Env = append(os.Environ(), "LANG=C.UTF-8")
		} else {
			cmd.Env = append(os.Environ(), "LANG=C.UTF-8", "LC_ALL=C.UTF-8")
		}
	}
	cmd.Dir = c.dir
	return cmd
}

// output runs a command and returns trimmed stdout (stderr discarded). Short timeout.
func (s *sessionUser) output(asUser bool, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := s.build(ctx, cmdSpec{args: args, asUser: asUser})
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()
	return strings.TrimSpace(out.String()), err
}

// stream runs a command and sends its combined output to log line by line.
func (s *sessionUser) stream(log Logger, c cmdSpec) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	cmd := s.build(ctx, c)
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	log("$ " + strings.Join(c.args, " "))
	if err := cmd.Start(); err != nil {
		pw.Close()
		return err
	}
	done := make(chan struct{})
	go func() {
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 64*1024), 1024*1024)
		for sc.Scan() {
			log(sc.Text())
		}
		close(done)
	}()
	err := cmd.Wait()
	pw.Close()
	<-done
	return err
}

func have(bin string) bool {
	_, err := exec.LookPath(bin)
	return err == nil
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// ---- distribution -------------------------------------------------------------------------

type distroFamily int

const (
	distroUnknown distroFamily = iota
	distroArch
	distroDebian
	distroFedora
)

type distro struct {
	Pretty string
	Family distroFamily
}

func detectDistro() distro {
	d := distro{Pretty: "Linux"}
	data, _ := os.ReadFile("/etc/os-release")
	vals := map[string]string{}
	for _, l := range strings.Split(string(data), "\n") {
		if k, v, ok := strings.Cut(l, "="); ok {
			vals[k] = strings.Trim(v, `"`)
		}
	}
	if v := vals["PRETTY_NAME"]; v != "" {
		d.Pretty = v
	}
	ids := " " + vals["ID"] + " " + vals["ID_LIKE"] + " "
	switch {
	case have("pacman") && (strings.Contains(ids, " arch ") || fileExists("/etc/arch-release")):
		d.Family = distroArch
	case have("apt-get") && (strings.Contains(ids, " debian ") || strings.Contains(ids, " ubuntu ")):
		d.Family = distroDebian
	case have("dnf") && (strings.Contains(ids, " fedora ") || strings.Contains(ids, " rhel ")):
		d.Family = distroFedora
	case have("pacman"):
		d.Family = distroArch
	case have("apt-get"):
		d.Family = distroDebian
	case have("dnf"):
		d.Family = distroFedora
	}
	return d
}

// depsInstallCommand returns the package-manager command that installs the build dependencies.
func depsInstallCommand(f distroFamily) []string {
	switch f {
	case distroArch:
		return []string{"pacman", "-S", "--needed", "--noconfirm", "base-devel", "git", "curl", "libpipewire", "bluez-libs"}
	case distroDebian:
		return []string{"apt-get", "install", "-y", "build-essential", "curl", "libspa-0.2-dev", "libbluetooth-dev", "libspa-0.2-bluetooth"}
	case distroFedora:
		return []string{"dnf", "install", "-y", "gcc", "curl", "pipewire-devel", "bluez-libs-devel"}
	}
	return nil
}

// findBluez5Dir returns PipeWire's bluez5 plugin directory.
func findBluez5Dir() string {
	cands := []string{"/usr/lib/spa-0.2/bluez5", "/usr/lib64/spa-0.2/bluez5"}
	if m, _ := filepath.Glob("/usr/lib/*/spa-0.2/bluez5"); m != nil {
		cands = append(cands, m...)
	}
	for _, d := range cands {
		if fileExists(filepath.Join(d, "libspa-codec-bluez5-sbc.so")) {
			return d
		}
	}
	return ""
}
