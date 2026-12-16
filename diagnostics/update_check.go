package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"

	"time"
)

var buildVersion = regexp.MustCompile(`^[0-9]{4}\.[0-9]{2}\.[0-9]{2}-[a-f0-9]{7,40}$`)

func knownVersion(value string) bool {
	return versionPattern.MatchString(value) || buildVersion.MatchString(value)
}

func configuredPatchline(value string) string {
	switch value {
	case "", "release":
		return "release"
	case "pre-release":
		return value
	default:
		return "custom"
	}
}

func (c *collector) installedVersion(data string, manifest string) (string, string) {
	// Native updates replace the JAR independently of the downloader's marker.
	if !truth(c.env("HYTALE_NATIVE_UPDATES")) {
		b, err := read(c.val("HYTALE_VERSION_FILE", filepath.Join(data, ".hytale-version")), 256)
		if value := strings.TrimSpace(string(b)); err == nil && knownVersion(value) {
			return value, "downloader_marker"
		}
	}
	if knownVersion(manifest) {
		return manifest, "jar_manifest"
	}
	return "", ""
}

type updateResult struct {
	SchemaVersion int    `json:"schema_version"`
	Patchline     string `json:"patchline"`
	Installed     string `json:"installed_version,omitempty"`
	Source        string `json:"installed_version_source,omitempty"`
	Available     string `json:"available_version,omitempty"`
	Status        string `json:"status"`
	Message       string `json:"message"`
}

// Store only a small response while continuing to drain excess child output.
type versionOutput struct {
	value    []byte
	overflow bool
}

func (b *versionOutput) Write(p []byte) (int, error) {
	if len(p) > 1024-len(b.value) {
		b.overflow = true
	} else if !b.overflow {
		b.value = append(b.value, p...)
	}
	return len(p), nil
}

func (c *collector) checkGameUpdate(ctx context.Context, arch string) updateResult {
	data := c.val("DATA_DIR", "/data")
	patchline := c.env("HYTALE_DOWNLOADER_PATCHLINE")
	r := updateResult{SchemaVersion: 1, Patchline: configuredPatchline(patchline)}
	fail := func(message string) updateResult {
		r.Status = "check_failed"
		r.Message = message
		return r
	}

	// Use the startup downloader's volume lock, even if startup locking was
	// disabled. A check never removes an existing lock.
	lock := filepath.Join(data, ".hytale-download-lock")
	if err := os.Mkdir(lock, 0700); err != nil {
		if os.IsExist(err) {
			return fail("Downloader is busy or a download lock remains. Retry after checking the active download.")
		}
		return fail("Cannot lock the data volume. Check write permissions.")
	}
	defer os.Remove(lock)
	server := c.val("SERVER_DIR", filepath.Join(data, "server"))
	manifest, _ := archive(c.val("HYTALE_SERVER_JAR", filepath.Join(server, "HytaleServer.jar")), false)
	r.Installed, r.Source = c.installedVersion(data, manifest["Implementation-Version"])

	downloader := filepath.Join(c.val("HYTALE_DOWNLOADER_DIR", filepath.Join(data, ".hytale-downloader")), "hytale-downloader")
	downloader, err := filepath.Abs(downloader)
	if err != nil || syscall.Access(downloader, 1) != nil {
		return fail("Downloader is unavailable. Provision it through a normal download first.")
	}
	if !nonempty(filepath.Join(data, ".hytale-downloader-credentials.json")) {
		return fail("Downloader login is missing. Complete a normal downloader login first.")
	}
	args := []string{"-print-version", "-skip-update-check"}
	if patchline != "" {
		args = append(args, "-patchline", patchline)
	}
	switch arch {
	case "amd64":
	case "arm64":
		args = append([]string{downloader}, args...)
		downloader = "qemu-x86_64-static"
	default:
		return fail("Unsupported downloader architecture.")
	}
	cmd := exec.CommandContext(ctx, downloader, args...)
	cmd.Dir = data
	cmd.WaitDelay = time.Second
	var output versionOutput
	cmd.Stdout = &output
	// Downloader logs may contain OAuth prompts or other sensitive values.
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		if ctx.Err() == context.Canceled {
			return fail("Version lookup interrupted.")
		}
		if ctx.Err() != nil {
			return fail("Version lookup timed out. Check connectivity and downloader login.")
		}
		return fail("Version lookup failed. Check downloader login, connectivity and emulator availability.")
	}
	value := strings.TrimSpace(string(output.value))
	if output.overflow || !knownVersion(value) {
		return fail("Downloader did not return a recognized game version. Check downloader login.")
	}
	r.Available = value
	switch {
	case r.Installed == "":
		r.Status, r.Message = "installed_unknown", "Installed version unknown."
	case r.Installed == value:
		r.Status, r.Message = "up_to_date", "Up to date."
	default:
		// The marker stores a version, not its patchline. A differing build
		// could be older or part of another channel.
		r.Status, r.Message = "different_version", "Different version available."
	}
	return r
}

func runUpdate(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("update check", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "")
	timeout := fs.Duration("timeout", 20*time.Second, "")
	if len(args) == 0 || args[0] != "check" || fs.Parse(args[1:]) != nil || fs.NArg() != 0 || *timeout <= 0 || *timeout > time.Minute {
		fmt.Fprintln(errOut, "Usage: hytale-cli update check [--json] [--timeout 20s]")
		return 2
	}
	signalCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(signalCtx, *timeout)
	defer cancel()
	c := collector{env: os.Getenv}
	r := c.checkGameUpdate(ctx, runtime.GOARCH)
	if *asJSON {
		if json.NewEncoder(out).Encode(r) != nil {
			return 1
		}
	} else {
		fmt.Fprintf(out, "Game update check\nConfigured channel: %s\n", r.Patchline)
		if r.Installed != "" {
			fmt.Fprintf(out, "Installed version: %s (%s)\n", r.Installed, r.Source)
		}
		if r.Available != "" {
			fmt.Fprintf(out, "Available version: %s\n", r.Available)
		}
		fmt.Fprintln(out, r.Message)
	}
	if r.Status == "check_failed" || r.Status == "installed_unknown" {
		return 1
	}
	return 0
}
