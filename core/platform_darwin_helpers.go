package main

import (
	"bytes"
	"encoding/xml"
	"path/filepath"
	"strings"
)

const (
	darwinLaunchDaemonLabel = "io.github.filefox.kot.ctl"
	darwinLaunchDaemonPlist = "/Library/LaunchDaemons/io.github.filefox.kot.ctl.plist"
	darwinElevatedBinDir    = "/Library/Application Support/kot/elevated"
)

func xmlEscape(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

// prepareDarwinElevateArgs rewrites kotctl launch arguments so launchd executes
// root-owned binaries staged outside TCC-protected folders (Downloads/Desktop/Documents/Volumes),
// while preserving -data-dir, -app-bin, -app-pid, and all other flags verbatim.
func prepareDarwinElevateArgs(args []string, stagedKotctl, stagedKot string) (daemonArgs []string, dataDir, origKotBin string) {
	daemonArgs = make([]string, 0, len(args)+1)
	daemonArgs = append(daemonArgs, stagedKotctl)

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-data-dir" && i+1 < len(args):
			dataDir = args[i+1]
			daemonArgs = append(daemonArgs, a, args[i+1])
			i++
		case strings.HasPrefix(a, "-data-dir="):
			dataDir = strings.TrimPrefix(a, "-data-dir=")
			daemonArgs = append(daemonArgs, a)
		case a == "-kot-bin" && i+1 < len(args):
			origKotBin = strings.TrimSpace(args[i+1])
			if origKotBin != "" && stagedKot != "" {
				daemonArgs = append(daemonArgs, a, stagedKot)
			} else {
				daemonArgs = append(daemonArgs, a, args[i+1])
			}
			i++
		case strings.HasPrefix(a, "-kot-bin="):
			origKotBin = strings.TrimSpace(strings.TrimPrefix(a, "-kot-bin="))
			if origKotBin != "" && stagedKot != "" {
				daemonArgs = append(daemonArgs, "-kot-bin="+stagedKot)
			} else {
				daemonArgs = append(daemonArgs, a)
			}
		default:
			daemonArgs = append(daemonArgs, a)
		}
	}
	return daemonArgs, dataDir, origKotBin
}

// buildDarwinLaunchDaemonPlist renders a valid transient LaunchDaemon plist.
// RunAtLoad and KeepAlive are intentionally false so macOS never auto-starts
// kotctl on reboot or restarts it after the GUI app exits; kickstart starts it once.
func buildDarwinLaunchDaemonPlist(label string, programArgs []string, logPath string) string {
	var b strings.Builder
	b.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n")
	b.WriteString("<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n")
	b.WriteString("<plist version=\"1.0\">\n")
	b.WriteString("<dict>\n")
	b.WriteString("  <key>Label</key>\n")
	b.WriteString("  <string>" + xmlEscape(label) + "</string>\n")
	b.WriteString("  <key>ProgramArguments</key>\n")
	b.WriteString("  <array>\n")
	for _, arg := range programArgs {
		b.WriteString("    <string>" + xmlEscape(arg) + "</string>\n")
	}
	b.WriteString("  </array>\n")
	b.WriteString("  <key>RunAtLoad</key>\n")
	b.WriteString("  <false/>\n")
	b.WriteString("  <key>KeepAlive</key>\n")
	b.WriteString("  <false/>\n")
	b.WriteString("  <key>EnvironmentVariables</key>\n")
	b.WriteString("  <dict>\n")
	b.WriteString("    <key>PATH</key>\n")
	b.WriteString("    <string>/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string>\n")
	b.WriteString("  </dict>\n")
	if strings.TrimSpace(logPath) != "" {
		b.WriteString("  <key>StandardOutPath</key>\n")
		b.WriteString("  <string>" + xmlEscape(logPath) + "</string>\n")
		b.WriteString("  <key>StandardErrorPath</key>\n")
		b.WriteString("  <string>" + xmlEscape(logPath) + "</string>\n")
	}
	b.WriteString("</dict>\n")
	b.WriteString("</plist>\n")
	return b.String()
}

// buildDarwinElevateShellScript generates the root shell snippet executed once by
// osascript. It stops any previous launchd job, unlinks before copying binaries
// (avoiding Apple Silicon Mach-O code-sign vnode invalidation), installs the
// plist with root:wheel 0644, and bootstraps + kickstarts it under launchd.
func buildDarwinElevateShellScript(srcKotctl, srcKot, tmpPlist, logPath string) string {
	stagedKotctl := filepath.Join(darwinElevatedBinDir, "kotctl")
	stagedKot := filepath.Join(darwinElevatedBinDir, "kot")

	lines := []string{
		"set -e",
		"/bin/launchctl bootout system/" + darwinLaunchDaemonLabel + " >/dev/null 2>&1 || true",
		"for _ in 1 2 3 4 5; do /bin/launchctl print system/" + darwinLaunchDaemonLabel + " >/dev/null 2>&1 || break; sleep 0.2; done",
		"mkdir -p " + shellQuote(darwinElevatedBinDir),
		"rm -f " + shellQuote(stagedKotctl),
		"cp -f " + shellQuote(srcKotctl) + " " + shellQuote(stagedKotctl),
		"chown root:wheel " + shellQuote(stagedKotctl),
		"chmod 755 " + shellQuote(stagedKotctl),
		"/usr/bin/xattr -d com.apple.quarantine " + shellQuote(stagedKotctl) + " 2>/dev/null || true",
	}
	if strings.TrimSpace(srcKot) != "" {
		lines = append(lines,
			"rm -f "+shellQuote(stagedKot),
			"cp -f "+shellQuote(srcKot)+" "+shellQuote(stagedKot),
			"chown root:wheel "+shellQuote(stagedKot),
			"chmod 755 "+shellQuote(stagedKot),
			"/usr/bin/xattr -d com.apple.quarantine "+shellQuote(stagedKot)+" 2>/dev/null || true",
		)
	}
	if strings.TrimSpace(logPath) != "" {
		lines = append(lines, ": > "+shellQuote(logPath)+" 2>/dev/null || true")
	}
	lines = append(lines,
		"rm -f "+shellQuote(darwinLaunchDaemonPlist),
		"cp -f "+shellQuote(tmpPlist)+" "+shellQuote(darwinLaunchDaemonPlist),
		"chown root:wheel "+shellQuote(darwinLaunchDaemonPlist),
		"chmod 644 "+shellQuote(darwinLaunchDaemonPlist),
		"/bin/launchctl enable system/"+darwinLaunchDaemonLabel+" >/dev/null 2>&1 || true",
		"/bin/launchctl bootstrap system "+shellQuote(darwinLaunchDaemonPlist),
		"/bin/launchctl kickstart -k system/"+darwinLaunchDaemonLabel,
	)
	return strings.Join(lines, "; ")
}
