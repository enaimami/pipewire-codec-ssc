package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func healthy() *state {
	return &state{
		Distro:        distro{Pretty: "Test", Family: distroArch},
		User:          &sessionUser{Name: "tester"},
		PWVersion:     "1.6.12",
		Bluez5Dir:     "/usr/lib/spa-0.2/bluez5",
		PluginFile:    "/usr/lib/spa-0.2/bluez5/" + pluginName,
		PackageInst:   true,
		RebuildScript: true,
		PluginLoaded:  true,
	}
}

// findingFor returns the first finding whose title contains sub.
func findingFor(fs []finding, sub string) *finding {
	for i := range fs {
		if strings.Contains(fs[i].Title, sub) {
			return &fs[i]
		}
	}
	return nil
}

func TestAnalyzeEdgeCases(t *testing.T) {
	cases := []struct {
		name  string
		mod   func(*state)
		title string
		level level
		fix   fixKind
	}{
		{"healthy", func(s *state) {}, "SSC plugin loaded", levelOK, fixNone},
		{"not installed", func(s *state) {
			s.PluginFile, s.RebuildScript, s.PackageInst, s.PluginLoaded = "", false, false, false
		}, "not installed", levelInfo, fixInstall},
		{"installed, build failed", func(s *state) { s.PluginFile, s.PluginLoaded = "", false },
			"was not built", levelError, fixRebuild},
		{"ABI mismatch after upgrade", func(s *state) { s.ABIMismatch, s.PluginLoaded = true, false },
			"does not match", levelError, fixRebuild},
		{"installed but not loaded", func(s *state) { s.PluginLoaded = false },
			"not loaded", levelWarn, fixRestartWP},
		{"slot owned by LC3plus", func(s *state) { s.PluginOwner = "pipewire-lc3plus" },
			"slot is taken", levelError, fixNone},
		{"missing deps", func(s *state) { s.MissingDeps = []string{"curl"} },
			"Missing build dependencies", levelWarn, fixInstallDeps},
		{"old dev override", func(s *state) { s.DevOverrides = []string{"/x/ssc.conf"} },
			"Old manual setup", levelWarn, fixCleanupDevOverride},
		{"no pipewire", func(s *state) { s.PWVersion = "" }, "PipeWire not found", levelError, fixNone},
		{"no bluez5 plugin", func(s *state) { s.Bluez5Dir = "" }, "Bluetooth plugin not found", levelError, fixNone},
		{"buds lost A2DP", func(s *state) {
			s.Cards = []card{{Description: "Buds", Active: "headset-head-unit"}}
		}, "no music profiles", levelWarn, fixNone},
		{"buds on AAC", func(s *state) {
			s.Cards = []card{{Description: "Buds", Active: "a2dp-sink", HasA2DP: true, HasSSC: true}}
		}, "supports SSC but uses a2dp-sink", levelInfo, fixNone},
		{"headphones without SSC", func(s *state) {
			s.Cards = []card{{Description: "Other", Active: "a2dp-sink", HasA2DP: true}}
		}, "does not offer SSC", levelInfo, fixNone},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := healthy()
			c.mod(s)
			f := findingFor(analyze(s), c.title)
			if f == nil {
				t.Fatalf("no finding containing %q in %+v", c.title, analyze(s))
			}
			if f.Level != c.level || f.Fix != c.fix {
				t.Errorf("%q: level %v fix %v, want %v %v", f.Title, f.Level, f.Fix, c.level, c.fix)
			}
		})
	}
}

func TestRedact(t *testing.T) {
	u := &sessionUser{Name: "enaimami"}
	in := "bluez_card.98_0D_6F_44_B4_65 dev 98:0D:6F:44:B4:65 /home/enaimami/x by enaimami"
	out := redact(in, u)
	for _, leak := range []string{"44_B4_65", "44:B4:65", "enaimami"} {
		if strings.Contains(out, leak) {
			t.Errorf("leaked %q: %s", leak, out)
		}
	}
	if !strings.Contains(out, "98:0D:6F:XX:XX:XX") {
		t.Errorf("vendor prefix should stay: %s", out)
	}
}

func TestIssueURLLength(t *testing.T) {
	if u := issueURL(strings.Repeat("x", 50000)); len(u) > 20000 {
		t.Errorf("issue URL too long: %d", len(u))
	}
}

// makeTarball builds a gzipped tar with the given entries (name -> content; "" = dir).
func makeTarball(t *testing.T, entries map[string]string) []byte {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range entries {
		h := &tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}
		if body == "" {
			h.Typeflag, h.Mode, h.Size = tar.TypeDir, 0o755, 0
		}
		tw.WriteHeader(h)
		tw.Write([]byte(body))
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func TestDownloadRejectsPathTraversal(t *testing.T) {
	bad := makeTarball(t, map[string]string{"../evil": "x"})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(bad) }))
	defer srv.Close()
	old := repoURLVar
	repoURLVar = srv.URL
	defer func() { repoURLVar = old }()

	dir := t.TempDir()
	if _, err := downloadSources(func(string) {}, dir); err == nil {
		t.Fatal("expected an error for ../ in the archive")
	}
	if fileExists(filepath.Join(filepath.Dir(dir), "evil")) {
		t.Fatal("file written outside the target directory")
	}
}

func TestDownloadGoodArchive(t *testing.T) {
	good := makeTarball(t, map[string]string{
		"repo-1/":                        "",
		"repo-1/packaging/arch/PKGBUILD": "x",
		"repo-1/scripts/pipewire-codec-ssc-rebuild": "x",
		"repo-1/src/a2dp-codec-ssc.c":               "x",
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/archive/main.tar.gz" {
			http.NotFound(w, r)
			return
		}
		w.Write(good)
	}))
	defer srv.Close()
	old := repoURLVar
	repoURLVar = srv.URL
	defer func() { repoURLVar = old }()

	src, err := downloadSources(func(string) {}, t.TempDir())
	if err != nil || !isRepo(src) {
		t.Fatalf("download: %v (src %s)", err, src)
	}
	os.RemoveAll(src)
}

func TestDownloadHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	old := repoURLVar
	repoURLVar = srv.URL
	defer func() { repoURLVar = old }()
	if _, err := downloadSources(func(string) {}, t.TempDir()); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("want HTTP 404 error, got %v", err)
	}
}
