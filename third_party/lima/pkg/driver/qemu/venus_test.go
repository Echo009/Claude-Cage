// SPDX-License-Identifier: Apache-2.0
package qemu

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/lima-vm/lima/v2/pkg/limatype"
)

func TestVenusHostKernel(t *testing.T) {
	for _, tc := range []struct {
		release string
		minor   int
		want    bool
	}{
		{"6.8.0-151-generic", 13, false}, {"6.13.0", 13, true},
		{"6.15.9", 16, false}, {"6.16.0", 16, true},
		{"7.0.0-44-generic\n", 16, true}, {"unknown", 13, false},
	} {
		if got := kernelAtLeast(tc.release, 6, tc.minor); got != tc.want {
			t.Errorf("kernel %q with minimum 6.%d: got %v, want %v", tc.release, tc.minor, got, tc.want)
		}
	}
	if _, _, err := checkVenusHost(context.Background(), "", nil, limatype.AARCH64); err == nil {
		t.Fatal("accepted an unsupported Venus guest architecture")
	}
}

func TestVenusRejectsQEMUExtraArgumentsBeforeProbing(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("Venus requires an x86-64 Linux host")
	}
	executable := filepath.Join(t.TempDir(), "qemu-fixture")
	if err := os.WriteFile(executable, []byte("#!/bin/sh\necho fixture-reached >&2\nexit 99\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("QEMU_SYSTEM_X86_64", `"`+executable+`" -no-reboot`)
	arch, system, display := limatype.X8664, limatype.LINUX, VenusDisplay
	config := Config{LimaYAML: &limatype.LimaYAML{Arch: &arch, OS: &system}}
	config.LimaYAML.Video.Display = &display
	if err := CheckVenusHost(t.Context(), arch); !errors.Is(err, errVenusQEMUArgs) {
		t.Fatalf("preflight returned %v", err)
	}
	if _, _, err := Cmdline(t.Context(), config); !errors.Is(err, errVenusQEMUArgs) {
		t.Fatalf("launch returned %v", err)
	}
	if exe, args, err := Exe(arch); err != nil || exe != executable || !slices.Equal(args, []string{"-no-reboot"}) {
		t.Fatalf("default QEMU command resolution changed: %q %v %v", exe, args, err)
	}
	display = "none"
	if _, _, err := Cmdline(t.Context(), config); err == nil || !strings.Contains(err.Error(), "fixture-reached") {
		t.Fatalf("default launch did not reach the configured QEMU executable: %v", err)
	}
}

func TestVenusQEMUArguments(t *testing.T) {
	for _, tc := range []struct {
		guestPAT bool
		accel    string
	}{{false, "kvm"}, {true, "kvm,honor-guest-pat=on"}} {
		want := []string{"-accel", tc.accel, "-machine", "q35,memory-backend=venus-ram",
			"-object", "memory-backend-memfd,id=venus-ram,size=1610612736,share=on"}
		if got := venusMachineArgs(tc.guestPAT, 1536<<20); !slices.Equal(got, want) {
			t.Errorf("got %v, want %v", got, want)
		}
	}
	if got := venusDisplayArg("/dev/dri/renderD129"); got != "egl-headless,rendernode=/dev/dri/renderD129" {
		t.Errorf("wrong display argument %q", got)
	}
	if venusDevice != "virtio-gpu-gl-pci,blob=on,hostmem=512M,venus=on" {
		t.Errorf("wrong GPU device argument %q", venusDevice)
	}
}
