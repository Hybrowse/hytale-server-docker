package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUpdateCheck(t *testing.T) {
	for _, tc := range []struct {
		name, arch, script, expected string
		busy, missingLogin           bool
	}{
		{"same", "amd64", "echo 2026.12.16-1234abc", "up_to_date", false, false},
		{"different", "arm64", "echo 2026.12.17-1234abc", "different_version", false, false},
		{"busy", "amd64", "exit 99", "check_failed", true, false},
		{"missing login", "amd64", "exit 99", "check_failed", false, true},
		{"oauth output", "amd64", "echo PRIVATE_DEVICE_CODE; exit 7", "check_failed", false, false},
		{"bad version", "amd64", "echo PRIVATE_DEVICE_CODE", "check_failed", false, false},
		{"timeout", "amd64", "exec sleep 10", "check_failed", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := t.TempDir()
			dir := filepath.Join(data, "downloader")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			put(t, filepath.Join(data, ".hytale-version"), "2026.12.16-1234abc")
			if !tc.missingLogin {
				put(t, filepath.Join(data, ".hytale-downloader-credentials.json"), "PRIVATE_REFRESH")
			}
			lock := filepath.Join(data, ".hytale-download-lock")
			if tc.busy {
				if err := os.Mkdir(lock, 0700); err != nil {
					t.Fatal(err)
				}
			}
			stub := filepath.Join(dir, "hytale-downloader")
			script := "#!/bin/sh\nset -eu\n[ -d .hytale-download-lock ]\n[ \"$*\" = '-print-version -skip-update-check -patchline pre-release' ]\n" + tc.script + "\n"
			if err := os.WriteFile(stub, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			emulator := filepath.Join(dir, "qemu-x86_64-static")
			if err := os.WriteFile(emulator, []byte("#!/bin/sh\nexec \"$@\"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			env := map[string]string{"DATA_DIR": data, "HYTALE_DOWNLOADER_DIR": dir, "HYTALE_DOWNLOADER_PATCHLINE": "pre-release"}
			c := collector{env: func(k string) string { return env[k] }}
			budget := 5 * time.Second
			if tc.name == "timeout" {
				budget = 100 * time.Millisecond
			}
			ctx, cancel := context.WithTimeout(context.Background(), budget)
			defer cancel()
			r := c.checkGameUpdate(ctx, tc.arch)
			if r.Status != tc.expected || r.Patchline != "pre-release" || strings.Contains(r.Message+r.Available, "PRIVATE") {
				t.Fatalf("unexpected result: %+v", r)
			}
			if tc.name == "timeout" && !strings.Contains(r.Message, "timed out") {
				t.Fatal(r.Message)
			}
			if exists(lock) != tc.busy {
				t.Fatal("incorrect lock state after check")
			}
		})
	}
}

func TestInstalledVersionSources(t *testing.T) {
	data := t.TempDir()
	put(t, filepath.Join(data, ".hytale-version"), "2026.12.16-1234abc")
	native := "false"
	c := collector{env: func(k string) string {
		if k == "HYTALE_NATIVE_UPDATES" {
			return native
		}
		return ""
	}}
	if v, s := c.installedVersion(data, "0.8.1"); v != "2026.12.16-1234abc" || s != "downloader_marker" {
		t.Fatalf("%s %s", v, s)
	}
	native = "true"
	if v, s := c.installedVersion(data, "0.8.1"); v != "0.8.1" || s != "jar_manifest" {
		t.Fatalf("%s %s", v, s)
	}
	if v, _ := c.installedVersion(data, "private"); v != "" {
		t.Fatal("arbitrary manifest text exposed")
	}
}
