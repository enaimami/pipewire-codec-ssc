package main

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// version is set at build time: -ldflags "-X main.version=v0.2.0". "dev" uses the main branch.
var version = "dev"

// repoURLVar is where sources are downloaded from (a variable so tests can point it elsewhere).
var repoURLVar = repoURL

// ---- sources: local clone or GitHub ----------------------------------------------------------

// isRepo reports whether dir looks like a checkout of this repository.
func isRepo(dir string) bool {
	return fileExists(filepath.Join(dir, "packaging/arch/PKGBUILD")) &&
		fileExists(filepath.Join(dir, "scripts/pipewire-codec-ssc-rebuild")) &&
		fileExists(filepath.Join(dir, "src/a2dp-codec-ssc.c"))
}

// localRepo finds a checkout next to the binary or the working directory (and their parents).
func localRepo() string {
	var starts []string
	if exe, err := os.Executable(); err == nil {
		starts = append(starts, filepath.Dir(exe))
	}
	if wd, err := os.Getwd(); err == nil {
		starts = append(starts, wd)
	}
	for _, s := range starts {
		for d, i := s, 0; i < 3; d, i = filepath.Dir(d), i+1 {
			if isRepo(d) {
				return d
			}
		}
	}
	return ""
}

// sourceRef is the git ref to download: the release tag, or main for dev builds.
func sourceRef() string {
	if version == "dev" || version == "" {
		return "main"
	}
	return version
}

// downloadSources fetches the repository tarball into dir and returns the extracted root.
func downloadSources(log Logger, dir string) (string, error) {
	ref := sourceRef()
	url := repoURLVar + "/archive/" + ref + ".tar.gz"
	log("Downloading " + url)
	client := &http.Client{Timeout: 2 * time.Minute}
	resp, err := client.Get(url)
	if err != nil {
		return "", fmt.Errorf("download failed (no network?): %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("download failed: HTTP %d for %s", resp.StatusCode, url)
	}
	gz, err := gzip.NewReader(resp.Body)
	if err != nil {
		return "", err
	}
	tr := tar.NewReader(gz)
	root := ""
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		// Reject absolute paths and "..": never write outside dir.
		clean := filepath.Clean(h.Name)
		if filepath.IsAbs(clean) || strings.HasPrefix(clean, "..") {
			return "", fmt.Errorf("unsafe path in archive: %s", h.Name)
		}
		if root == "" {
			root = strings.SplitN(clean, string(filepath.Separator), 2)[0]
		}
		target := filepath.Join(dir, clean)
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return "", err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return "", err
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(h.Mode)&0o755|0o644)
			if err != nil {
				return "", err
			}
			_, err = io.Copy(f, io.LimitReader(tr, 50<<20))
			f.Close()
			if err != nil {
				return "", err
			}
		}
	}
	src := filepath.Join(dir, root)
	if !isRepo(src) {
		return "", fmt.Errorf("downloaded archive does not look like %s", repoURLVar)
	}
	log("Sources ready: " + src)
	return src, nil
}

// prepareSources returns a source tree the build can use: a local clone, or a fresh download
// into a temporary directory owned by the desktop user (makepkg refuses to run as root).
func prepareSources(log Logger, u *sessionUser) (src string, cleanup func(), err error) {
	cleanup = func() {}
	tmp, err := os.MkdirTemp("", "ssc-helper-")
	if err != nil {
		return "", cleanup, err
	}
	cleanup = func() { os.RemoveAll(tmp) }

	if repo := localRepo(); repo != "" {
		log("Using local sources: " + repo)
		// Copy so the build never writes into the user's checkout as root.
		dst := filepath.Join(tmp, "src")
		if err := exec.Command("cp", "-a", repo, dst).Run(); err != nil {
			return "", cleanup, fmt.Errorf("copying sources: %w", err)
		}
		src = dst
	} else {
		log("No local checkout found, fetching release " + sourceRef() + " from GitHub")
		if src, err = downloadSources(log, tmp); err != nil {
			return "", cleanup, err
		}
	}
	if isRoot() && u != nil {
		uid, _ := strconv.Atoi(u.UID)
		gid, _ := strconv.Atoi(u.GID)
		filepath.Walk(tmp, func(p string, _ os.FileInfo, _ error) error {
			return os.Lchown(p, uid, gid)
		})
	}
	return src, cleanup, nil
}

// ---- install / uninstall / rebuild --------------------------------------------------------------

func installDeps(log Logger, st *state) error {
	cmd := depsInstallCommand(st.Distro.Family)
	if cmd == nil {
		return fmt.Errorf("unknown distribution: install a C compiler, curl, PipeWire SPA and BlueZ headers yourself")
	}
	return st.User.stream(log, cmdSpec{args: cmd})
}

func install(log Logger, st *state) error {
	if st.PluginOwner != "" && st.PluginOwner != pkgName {
		return fmt.Errorf("%s belongs to package %s; refusing to replace it", st.PluginFile, st.PluginOwner)
	}
	src, cleanup, err := prepareSources(log, st.User)
	defer cleanup()
	if err != nil {
		return err
	}
	u := st.User

	if st.Distro.Family == distroArch && have("makepkg") {
		dir := filepath.Join(src, "packaging/arch")
		log("Building the Arch package as " + u.Name + " (makepkg does not run as root)")
		if err := u.stream(log, cmdSpec{args: []string{"makepkg", "-f", "--noconfirm"}, asUser: true, dir: dir}); err != nil {
			return fmt.Errorf("makepkg failed: %w", err)
		}
		pkgs, _ := filepath.Glob(filepath.Join(dir, pkgName+"-*.pkg.tar.*"))
		if len(pkgs) == 0 {
			return fmt.Errorf("makepkg produced no package")
		}
		if err := u.stream(log, cmdSpec{args: []string{"pacman", "-U", "--noconfirm", pkgs[len(pkgs)-1]}}); err != nil {
			return fmt.Errorf("pacman -U failed: %w", err)
		}
	} else {
		if err := u.stream(log, cmdSpec{args: []string{"bash", filepath.Join(src, "install.sh")}, dir: src}); err != nil {
			return fmt.Errorf("install.sh failed: %w", err)
		}
	}
	if !fileExists(filepath.Join(findBluez5Dir(), pluginName)) {
		return fmt.Errorf("installation finished but the plugin was not built; see the log above")
	}
	return restartWirePlumber(log, u)
}

func uninstall(log Logger, st *state) error {
	u := st.User
	if st.Distro.Family == distroArch && st.PackageInst {
		if err := u.stream(log, cmdSpec{args: []string{"pacman", "-R", "--noconfirm", pkgName}}); err != nil {
			return err
		}
	} else {
		// install.sh --uninstall, from a local or downloaded copy
		src, cleanup, err := prepareSources(log, u)
		defer cleanup()
		if err != nil {
			return err
		}
		if err := u.stream(log, cmdSpec{args: []string{"bash", filepath.Join(src, "install.sh"), "--uninstall"}, dir: src}); err != nil {
			return err
		}
	}
	return restartWirePlumber(log, u)
}

func rebuild(log Logger, st *state) error {
	if !fileExists(rebuildPath) {
		return fmt.Errorf("not installed: %s is missing", rebuildPath)
	}
	if err := st.User.stream(log, cmdSpec{args: []string{rebuildPath, "--force"}}); err != nil {
		return err
	}
	return restartWirePlumber(log, st.User)
}

func restartWirePlumber(log Logger, u *sessionUser) error {
	log("Restarting WirePlumber (Bluetooth audio drops for a moment)")
	return u.stream(log, cmdSpec{args: []string{"systemctl", "--user", "restart", "wireplumber"}, asUser: true})
}

func cleanupDevOverrides(log Logger, st *state) error {
	for _, p := range st.DevOverrides {
		log("Removing " + p)
		if err := os.Remove(p); err != nil {
			return err
		}
		os.Remove(filepath.Dir(p)) // only succeeds when empty
	}
	u := st.User
	if err := u.stream(log, cmdSpec{args: []string{"systemctl", "--user", "daemon-reload"}, asUser: true}); err != nil {
		return err
	}
	return u.stream(log, cmdSpec{args: []string{"systemctl", "--user", "restart", "pipewire", "pipewire-pulse", "wireplumber"}, asUser: true})
}

// ---- headphones -----------------------------------------------------------------------------------

func setSSC(log Logger, u *sessionUser, c card) error {
	return u.stream(log, cmdSpec{args: []string{"pactl", "set-card-profile", c.Name, "a2dp-sink-ssc"}, asUser: true})
}

func reconnect(log Logger, u *sessionUser, c card) error {
	if c.Address == "" {
		return fmt.Errorf("no Bluetooth address for %s", c.Description)
	}
	if err := u.stream(log, cmdSpec{args: []string{"bluetoothctl", "disconnect", c.Address}}); err != nil {
		log("disconnect: " + err.Error())
	}
	time.Sleep(3 * time.Second)
	return u.stream(log, cmdSpec{args: []string{"bluetoothctl", "--timeout", "20", "connect", c.Address}})
}
