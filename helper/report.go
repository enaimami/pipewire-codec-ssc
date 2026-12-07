package main

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

var (
	macColon = regexp.MustCompile(`(?i)\b([0-9a-f]{2})[:_]([0-9a-f]{2})[:_]([0-9a-f]{2})[:_]([0-9a-f]{2})[:_]([0-9a-f]{2})[:_]([0-9a-f]{2})\b`)
	homePath = regexp.MustCompile(`/home/[^/\s]+`)
)

// redact hides personal details: the device-specific half of Bluetooth addresses, home paths
// and the user name. The vendor half of an address (OUI) stays, it identifies the maker.
func redact(s string, u *sessionUser) string {
	s = macColon.ReplaceAllString(s, "$1:$2:$3:XX:XX:XX")
	s = homePath.ReplaceAllString(s, "/home/USER")
	if u != nil && len(u.Name) > 2 {
		s = strings.ReplaceAll(s, u.Name, "USER")
	}
	return s
}

func levelTag(l level) string {
	return [...]string{"OK", "INFO", "WARN", "ERROR"}[l]
}

// buildReport collects diagnostics for a bug report. Nothing is sent anywhere by this function.
func buildReport(st *state) string {
	var b strings.Builder
	w := func(f string, a ...any) { fmt.Fprintf(&b, f+"\n", a...) }

	w("### ssc-helper report")
	w("- helper: %s", version)
	w("- distro: %s", st.Distro.Pretty)
	if st.User != nil {
		if k, err := st.User.output(false, "uname", "-r"); err == nil {
			w("- kernel: %s", k)
		}
	}
	w("- PipeWire: %s", orNone(st.PWVersion))
	w("- bluez5 dir: %s", orNone(st.Bluez5Dir))
	w("- plugin file: %s (owner: %s)", orNone(st.PluginFile), orNone(st.PluginOwner))
	w("- installed: %v, loaded in WirePlumber: %v, ABI mismatch: %v", st.installed(), st.PluginLoaded, st.ABIMismatch)
	if len(st.MissingDeps) > 0 {
		w("- missing deps: %s", strings.Join(st.MissingDeps, ", "))
	}
	w("")
	w("#### Findings")
	for _, f := range st.Findings {
		w("- [%s] %s", levelTag(f.Level), f.Title)
	}
	w("")
	w("#### Bluetooth audio devices")
	if len(st.Cards) == 0 {
		w("(none connected)")
	}
	for _, c := range st.Cards {
		w("- %s, active: %s, SSC offered: %v, A2DP: %v", c.Description, c.Active, c.HasSSC, c.HasA2DP)
	}
	if st.User != nil {
		if log, err := st.User.output(true, "journalctl", "--user", "-u", "wireplumber", "-b", "--no-pager", "-q",
			"-n", "2000", "-o", "cat"); err == nil {
			var keep []string
			for _, l := range strings.Split(log, "\n") {
				ll := strings.ToLower(l)
				if strings.Contains(ll, "ssc") || strings.Contains(ll, "lc3plus") ||
					strings.Contains(ll, "codec") || strings.Contains(l, " E ") || strings.Contains(l, " W ") {
					keep = append(keep, l)
				}
			}
			if len(keep) > 40 {
				keep = keep[len(keep)-40:]
			}
			w("")
			w("#### WirePlumber log (filtered, last %d lines)", len(keep))
			w("```")
			for _, l := range keep {
				w("%s", l)
			}
			w("```")
		}
	}
	return redact(b.String(), st.User)
}

func orNone(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// issueURL opens a new GitHub issue with the report prefilled. GitHub limits URL length, so
// a long report is cut; the full text is on the clipboard.
func issueURL(report string) string {
	body := "**What happened?**\n\n\n**Headphones model:**\n\n" + report
	if len(body) > 6000 {
		body = body[:6000] + "\n...(truncated, full report was copied to the clipboard)"
	}
	return repoURL + "/issues/new?title=" + url.QueryEscape("[helper] ") + "&body=" + url.QueryEscape(body)
}
