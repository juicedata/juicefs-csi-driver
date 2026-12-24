package grace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestChangedPodSpecMountOptions(t *testing.T) {
	cmd := func(options string) []string {
		return []string{"/sbin/mount.juicefs", "vol", "/jfs", "-o", options}
	}
	tests := []struct {
		name            string
		current, target []string
		want            []string
	}{
		{name: "unrelated option", current: cmd("cache-size=1,cache-dir=/cache"), target: cmd("cache-dir=/cache,cache-size=2")},
		{name: "cache dir added", current: cmd("cache-size=1"), target: cmd("cache-size=1,cache-dir=/cache"), want: []string{"cache-dir"}},
		{name: "cache dir changed", current: cmd("cache-dir=/cache1"), target: cmd("cache-dir=/cache2"), want: []string{"cache-dir"}},
		{name: "cache dir removed", current: cmd("cache-dir=/cache"), target: cmd("cache-size=1")},
		{name: "rsa key added", current: cmd("cache-size=1"), target: cmd("rsa-key=/root/.rsa/rsa-key.pem"), want: []string{"rsa-key"}},
		{name: "both changed", current: cmd("cache-dir=/cache1"), target: cmd("rsa-key=/root/.rsa/rsa-key.pem,cache-dir=/cache2"), want: []string{"cache-dir", "rsa-key"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := changedPodSpecMountOptions(tt.current, tt.target); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("changedPodSpecMountOptions() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestPodSpecMountOptionsWarning(t *testing.T) {
	target := SidecarUpgradeTarget{Namespace: "default", PodName: "app", ContainerName: "jfs-mount"}
	got := podSpecMountOptionsWarning(target, []string{"cache-dir", "rsa-key"})
	want := "WARNING [default/app/jfs-mount] changed mount options [cache-dir rsa-key] require corresponding pod spec to take effect"
	if got != want {
		t.Fatalf("podSpecMountOptionsWarning() = %q, want %q", got, want)
	}
}

func TestMountArgumentSkipMessageStatus(t *testing.T) {
	target := SidecarUpgradeTarget{Namespace: "default", PodName: "app", ContainerName: "jfs-mount"}
	tests := []struct {
		name         string
		updateBinary bool
		wantPrefix   string
	}{
		{name: "args only marks whole upgrade skipped", wantPrefix: "POD-SKIP "},
		{name: "binary update continues without skip status", updateBinary: true, wantPrefix: "WARNING "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := mountArgumentSkipMessage(target, "unsupported version", tt.updateBinary)
			if !strings.HasPrefix(got, tt.wantPrefix) {
				t.Fatalf("mountArgumentSkipMessage() = %q, want prefix %q", got, tt.wantPrefix)
			}
			if tt.updateBinary && strings.Contains(got, "POD-SKIP") {
				t.Fatalf("mountArgumentSkipMessage() = %q, must not mark a continuing binary update as skipped", got)
			}
		})
	}
}

func TestSupportsSidecarRestartArgs(t *testing.T) {
	for _, tt := range []struct {
		version string
		want    bool
	}{
		{version: "5.4.2"},
		{version: "5.4.3", want: true},
		{version: "5.4.3 (2026-09-09 abcdef)", want: true},
		{version: "5.4.4", want: true},
		{version: "6.0.0", want: true},
		{version: "unknown"},
		{version: ""},
	} {
		t.Run(tt.version, func(t *testing.T) {
			if got := supportsSidecarRestartArgs(tt.version); got != tt.want {
				t.Fatalf("supportsSidecarRestartArgs(%q) = %v, want %v", tt.version, got, tt.want)
			}
		})
	}
}

func TestSupportsSidecarRestartArgsRequiresTargetAndSupervisor(t *testing.T) {
	for _, tt := range []struct {
		name               string
		target, supervisor string
		want               bool
	}{
		{name: "both supported", target: "5.4.3", supervisor: "5.4.3", want: true},
		{name: "old target", target: "5.4.2", supervisor: "5.4.3"},
		{name: "old supervisor after in-place binary replacement", target: "5.4.3", supervisor: "5.3.13"},
		{name: "unknown supervisor", target: "5.4.3"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := supportsSidecarRestartArgsForProcesses(tt.target, tt.supervisor); got != tt.want {
				t.Fatalf("supportsSidecarRestartArgsForProcesses(%q, %q) = %v, want %v", tt.target, tt.supervisor, got, tt.want)
			}
		})
	}
}

func TestMarshalSidecarRestartArgsPreservesOrderedArgv(t *testing.T) {
	argv := []string{"/sbin/mount.juicefs", "volume name", "/jfs/path", "-o", "cache-dir=/cache dir", ""}
	payload, err := marshalSidecarRestartArgs(argv)
	if err != nil {
		t.Fatalf("marshalSidecarRestartArgs() error = %v", err)
	}
	var got []string
	if err := json.Unmarshal(payload, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, argv) {
		t.Fatalf("args = %#v, want %#v", got, argv)
	}
}

func TestValidateRestartedCommand(t *testing.T) {
	desired := []string{"/usr/bin/juicefs", "volume", "/jfs/path", "-o", "foreground,no-update"}
	actual := append([]string{"/usr/local/juicefs/mount/jfsmount"}, desired[1:]...)
	if err := validateRestartedCommand(101, 102, actual, desired); err != nil {
		t.Fatalf("validateRestartedCommand() error = %v", err)
	}
	if err := validateRestartedCommand(101, 101, actual, desired); err == nil {
		t.Fatal("expected unchanged PID error")
	}
	actual[len(actual)-1] = "foreground"
	if err := validateRestartedCommand(101, 102, actual, desired); err == nil {
		t.Fatal("expected argv mismatch error")
	}
}

func TestValidateRestartedCommandLengthMismatchIncludesArgv(t *testing.T) {
	actual := []string{"/usr/local/juicefs/mount/jfsmount", "mount", "volume", "/jfs/path", "-o", "foreground", "--cache-size", "1024"}
	expected := []string{"/sbin/mount.juicefs", "volume", "/jfs/path", "-o", "foreground,cache-size=1024"}

	err := validateRestartedCommand(101, 102, actual, expected)
	if err == nil {
		t.Fatal("expected argv length mismatch error")
	}
	want := fmt.Sprintf("mount argv length mismatch: got 8 (actual %q), want 5 (expected %q)", actual, expected)
	if err.Error() != want {
		t.Fatalf("error = %q, want %q", err, want)
	}
}

func TestSidecarRestartArgsPathUsesSupervisorPID(t *testing.T) {
	if got := sidecarRestartArgsPath(42); got != "/tmp/jfs_restart_args.42" {
		t.Fatalf("path = %q", got)
	}
}

func TestRestartArgsWriteCommandIsAtomicAndPrivate(t *testing.T) {
	want := `set -e; umask 077; tmp=/tmp/jfs_restart_args.42.tmp.$$; trap 'rm -f "$tmp"' EXIT; cat >"$tmp"; chmod 600 "$tmp"; mv -f "$tmp" /tmp/jfs_restart_args.42; trap - EXIT`
	if got := restartArgsWriteCommand(42); got != want {
		t.Fatalf("command = %q, want %q", got, want)
	}
}

func TestParseJfsConfigMountArgv(t *testing.T) {
	tests := []struct {
		name      string
		metaArgs  string
		mountPath string
		want      []string
		wantOK    bool
	}{
		{
			name:      "standard long mount argv",
			metaArgs:  "/usr/local/juicefs/mount/jfsmount chaos-test /jfs/9f750d1e-fa8b-429c-b9be-6752a82fb304 -o foreground,no-update,cache-group=cachegroup,no-sharing,cache-size=10,cache-dir=/data/cache,enable-acl,enable-xattr,subdir=pvc-9f750d1e-fa8b-429c-b9be-6752a82fb304",
			mountPath: "/jfs/9f750d1e-fa8b-429c-b9be-6752a82fb304",
			want: []string{
				"/usr/local/juicefs/mount/jfsmount",
				"chaos-test",
				"/jfs/9f750d1e-fa8b-429c-b9be-6752a82fb304",
				"-o",
				"foreground,no-update,cache-group=cachegroup,no-sharing,cache-size=10,cache-dir=/data/cache,enable-acl,enable-xattr,subdir=pvc-9f750d1e-fa8b-429c-b9be-6752a82fb304",
			},
			wantOK: true,
		},
		{
			name:      "preserves spaces inside options",
			metaArgs:  "/sbin/mount.juicefs myvol /jfs/mp -o foreground,cache-dir=/cache dir,no-update",
			mountPath: "/jfs/mp",
			want:      []string{"/sbin/mount.juicefs", "myvol", "/jfs/mp", "-o", "foreground,cache-dir=/cache dir,no-update"},
			wantOK:    true,
		},
		{
			name:      "empty metaArgs",
			metaArgs:  "",
			mountPath: "/jfs/mp",
			wantOK:    false,
		},
		{
			name:      "mismatched mountPath",
			metaArgs:  "/sbin/mount.juicefs myvol /jfs/other -o foreground",
			mountPath: "/jfs/mp",
			wantOK:    false,
		},
		{
			name:      "missing -o flag",
			metaArgs:  "/sbin/mount.juicefs myvol /jfs/mp",
			mountPath: "/jfs/mp",
			wantOK:    false,
		},
		{
			name:      "missing source",
			metaArgs:  "/sbin/mount.juicefs /jfs/mp -o foreground",
			mountPath: "/jfs/mp",
			wantOK:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := parseJfsConfigMountArgv(tt.metaArgs, tt.mountPath)
			if ok != tt.wantOK {
				t.Fatalf("parseJfsConfigMountArgv() ok = %v, want %v (got=%#v)", ok, tt.wantOK, got)
			}
			if ok && !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("parseJfsConfigMountArgv() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestCheckMountRestartLogErrors(t *testing.T) {
	t.Run("normal restart logs pass", func(t *testing.T) {
		logs := "2026/12/20 received signal hangup\n2026/12/20 JuiceFS version 5.4.3\n"
		if err := checkMountRestartLogErrors(logs); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("busy fuse session returns conflict error", func(t *testing.T) {
		logs := "received signal hangup\nFUSE session is busy, don't restart\n"
		err := checkMountRestartLogErrors(logs)
		var conflictErr *MountOptionsConflictError
		if !errors.As(err, &conflictErr) {
			t.Fatalf("err = %T (%v), want *MountOptionsConflictError", err, err)
		}
	})

	t.Run("rollback returns validation error", func(t *testing.T) {
		logs := "received signal hangup\nunknown flag: --bad\nmount process with new args exited in 120ms, rollback to previous args\n"
		err := checkMountRestartLogErrors(logs)
		var valErr *MountOptionsValidationError
		if !errors.As(err, &valErr) {
			t.Fatalf("err = %T (%v), want *MountOptionsValidationError", err, err)
		}
		if !strings.Contains(err.Error(), "unknown flag: --bad") {
			t.Fatalf("expected diagnostic log context in error, got %q", err.Error())
		}
	})

	t.Run("flush failed returns error", func(t *testing.T) {
		logs := "received signal hangup\nflush buffered data failed: connection refused, don't restart\n"
		err := checkMountRestartLogErrors(logs)
		if err == nil || !strings.Contains(err.Error(), "flush buffered data failed") {
			t.Fatalf("err = %v, want flush failed error", err)
		}
	})

	t.Run("stale error before last sighup is ignored", func(t *testing.T) {
		logs := "received signal hangup\nrollback to previous args\nreceived signal hangup\nJuiceFS version 5.4.3\n"
		if err := checkMountRestartLogErrors(logs); err != nil {
			t.Fatalf("unexpected error for stale rollback before last sighup: %v", err)
		}
	})
}

func TestWithDefaultTimeout(t *testing.T) {
	ctx, cancel := withDefaultTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	deadline, ok := ctx.Deadline()
	if !ok {
		t.Fatal("expected deadline to be set on background context")
	}
	if remaining := time.Until(deadline); remaining <= 0 || remaining > 100*time.Millisecond {
		t.Fatalf("unexpected deadline remaining: %v", remaining)
	}

	shortParent, shortCancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer shortCancel()
	parentDeadline, _ := shortParent.Deadline()
	child, childCancel := withDefaultTimeout(shortParent, time.Second)
	defer childCancel()
	childDeadline, _ := child.Deadline()
	if !childDeadline.Equal(parentDeadline) {
		t.Fatalf("expected shorter parent deadline %v to be preserved, got %v", parentDeadline, childDeadline)
	}
}
