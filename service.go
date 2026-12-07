package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// serviceName names the background service. A non-default CLOWDER_HOME gets
// its own, so several groups can run under one account.
func serviceName() string {
	if os.Getenv("CLOWDER_HOME") == "" {
		return "clowder"
	}
	sum := sha256.Sum256([]byte(homeDir()))
	return "clowder-" + hex.EncodeToString(sum[:4])
}

func logPath() string { return filepath.Join(homeDir(), "daemon.log") }

// ensureUp starts the daemon if it isn't running and waits for this machine's
// address, which invites and joins need.
func ensureUp() (*State, error) {
	if !running() {
		if err := up(); err != nil {
			return nil, err
		}
	}
	return waitUp()
}

// waitUp waits for the daemon to report this machine's address.
func waitUp() (*State, error) {
	deadline := time.Now().Add(time.Minute)
	for time.Now().Before(deadline) {
		st, err := read()
		if err != nil {
			return nil, err
		}
		if st.Me().Removed {
			return nil, errors.New("this machine was removed from its group; run clowder reset to start fresh")
		}
		if started() && st.Me().Addr != "" {
			return st, nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	return nil, fmt.Errorf("clowder didn't start; see %s", logPath())
}

// started reports whether this home's daemon has its tunnel up: the daemon
// that holds the lock has written its status, which it does only after that.
func started() bool {
	pid := daemonPID()
	s, err := readStatus()
	return pid != 0 && err == nil && s.PID == pid
}

// upCmd is clowder up: it installs the service for this binary and restarts
// it, so that an upgraded binary takes over from a running daemon.
func upCmd() error {
	was := running()
	if err := up(); err != nil {
		return err
	}
	if _, err := waitUp(); err != nil {
		return err
	}
	if was {
		fmt.Fprintln(out, "clowder restarted. clowder down stops it.")
	} else {
		fmt.Fprintln(out, "clowder is running. clowder down stops it.")
	}
	return nil
}

func downCmd() error {
	was := running()
	if err := down(); err != nil {
		return err
	}
	if was {
		fmt.Fprintln(out, "clowder stopped. clowder up starts it again.")
	} else {
		fmt.Fprintln(out, "clowder wasn't running; nothing to do.")
	}
	return nil
}

// up writes the background service's definition for this binary and
// (re)starts it, stopping any daemon already running for this home. With
// CLOWDER_NO_SERVICE set, it starts a detached daemon instead, for containers
// and tests.
func up() error {
	if _, err := read(); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	switch {
	case os.Getenv("CLOWDER_NO_SERVICE") != "" || runtime.GOOS != "darwin" && runtime.GOOS != "linux":
		if err := stopDaemon(); err != nil {
			return err
		}
		return startDetached(exe)
	case runtime.GOOS == "darwin":
		return launchdUp(exe)
	default:
		return systemdUp(stableExe(exe))
	}
}

func down() error {
	if os.Getenv("CLOWDER_NO_SERVICE") == "" {
		switch runtime.GOOS {
		case "darwin":
			exec.Command("launchctl", "bootout", launchdTarget()).Run()
			os.Remove(launchdPlist())
		case "linux":
			exec.Command("systemctl", "--user", "disable", "--now", serviceName()+".service").Run()
			os.Remove(systemdUnit())
		}
	}
	if err := stopDaemon(); err != nil {
		return err
	}
	os.Remove(statusPath())
	return nil
}

// stopDaemon signals the daemon that holds this home's lock until none does.
// It asks with SIGTERM for 10 seconds, then forces it with SIGKILL.
func stopDaemon() error {
	sig := syscall.SIGTERM
	deadline := time.Now().Add(10 * time.Second)
	for {
		pid := daemonPID()
		if pid == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			if sig == syscall.SIGKILL {
				return fmt.Errorf("couldn't stop clowder (pid %d)", pid)
			}
			sig, deadline = syscall.SIGKILL, time.Now().Add(5*time.Second)
		}
		syscall.Kill(pid, sig)
		time.Sleep(100 * time.Millisecond)
	}
}

func startDetached(exe string) error {
	logf, err := os.OpenFile(logPath(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer logf.Close()
	cmd := exec.Command(exe, "daemon")
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func launchdLabel() string  { return "com.campfireshuffle." + serviceName() }
func launchdTarget() string { return fmt.Sprintf("gui/%d/%s", os.Getuid(), launchdLabel()) }
func launchdPlist() string {
	return filepath.Join(os.Getenv("HOME"), "Library", "LaunchAgents", launchdLabel()+".plist")
}

func launchdUp(exe string) error {
	env := ""
	if h := os.Getenv("CLOWDER_HOME"); h != "" {
		env = fmt.Sprintf("\n  <key>EnvironmentVariables</key>\n  <dict><key>CLOWDER_HOME</key><string>%s</string></dict>", xmlEscape(h))
	}
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>%s</string>
  <key>ProgramArguments</key>
  <array><string>%s</string><string>daemon</string></array>%s
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>StandardErrorPath</key><string>%s</string>
</dict>
</plist>
`, launchdLabel(), xmlEscape(exe), env, xmlEscape(logPath()))
	if err := os.MkdirAll(filepath.Dir(launchdPlist()), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(launchdPlist(), []byte(plist), 0o644); err != nil {
		return err
	}
	exec.Command("launchctl", "bootout", launchdTarget()).Run()
	if err := stopDaemon(); err != nil {
		return err
	}
	out, err := exec.Command("launchctl", "bootstrap", fmt.Sprintf("gui/%d", os.Getuid()), launchdPlist()).CombinedOutput()
	if err != nil {
		return fmt.Errorf("launchctl bootstrap: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func xmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

func systemdUnit() string {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		dir = filepath.Join(os.Getenv("HOME"), ".config")
	}
	return filepath.Join(dir, "systemd", "user", serviceName()+".service")
}

func systemdUp(exe string) error {
	env := ""
	if h := os.Getenv("CLOWDER_HOME"); h != "" {
		env = fmt.Sprintf("Environment=CLOWDER_HOME=%s\n", h)
	}
	unit := fmt.Sprintf(`[Unit]
Description=clowder

[Service]
ExecStart=%s daemon
%sRestart=always
RestartSec=2

[Install]
WantedBy=default.target
`, exe, env)
	if err := os.MkdirAll(filepath.Dir(systemdUnit()), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(systemdUnit(), []byte(unit), 0o644); err != nil {
		return err
	}
	exec.Command("systemctl", "--user", "stop", serviceName()+".service").Run()
	if err := stopDaemon(); err != nil {
		return err
	}
	for _, args := range [][]string{
		{"--user", "daemon-reload"},
		{"--user", "enable", "--now", serviceName() + ".service"},
	} {
		if out, err := exec.Command("systemctl", args...).CombinedOutput(); err != nil {
			return fmt.Errorf("systemctl %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

// stableExe returns the path the service should run for exe. Homebrew keeps
// the binary in a versioned Cellar directory that an upgrade deletes, so for
// <prefix>/Cellar/clowder/<version>/bin/clowder it returns the link
// <prefix>/bin/clowder, if that exists.
func stableExe(exe string) string {
	ver := filepath.Dir(filepath.Dir(exe))
	if filepath.Base(exe) != "clowder" || filepath.Base(filepath.Dir(exe)) != "bin" ||
		filepath.Base(filepath.Dir(ver)) != "clowder" || filepath.Base(filepath.Dir(filepath.Dir(ver))) != "Cellar" {
		return exe
	}
	link := filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(ver))), "bin", "clowder")
	if _, err := os.Stat(link); err != nil {
		return exe
	}
	return link
}
