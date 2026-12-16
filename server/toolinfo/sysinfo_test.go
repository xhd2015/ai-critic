package toolinfo

import (
	"strings"
	"testing"
)

// TestParseOSRelease: the file is shell-like key=value, sometimes quoted, and a
// minimal image may only have NAME.
func TestParseOSRelease(t *testing.T) {
	data := `NAME="Alibaba Cloud Linux"
VERSION="8.8 (LTS)"
ID="alinux"
ID_LIKE="rhel fedora"
PRETTY_NAME="Alibaba Cloud Linux 8.8 (LTS)"
# a comment
VERSION_ID="8.8"
`
	release := parseOSRelease(data)
	if release["PRETTY_NAME"] != "Alibaba Cloud Linux 8.8 (LTS)" {
		t.Fatalf("PRETTY_NAME = %q", release["PRETTY_NAME"])
	}
	if release["ID"] != "alinux" || release["ID_LIKE"] != "rhel fedora" {
		t.Fatalf("release = %v", release)
	}
	if _, ok := release["# a comment"]; ok {
		t.Fatal("a comment line was parsed as a key")
	}
	if got := parseOSRelease("NAME=Minimal\n")["PRETTY_NAME"]; got != "" {
		t.Fatalf("a minimal image has no PRETTY_NAME, got %q", got)
	}
}

// TestParseCPUInfo: two sockets, eight cores, sixteen threads, and the
// hypervisor flag that tells us the machine is virtual.
func TestParseCPUInfo(t *testing.T) {
	block := func(processor, socket, core string) string {
		return "processor\t: " + processor + "\n" +
			"vendor_id\t: GenuineIntel\n" +
			"model name\t: Intel(R) Xeon(R) Platinum 8269CY CPU @ 2.50GHz\n" +
			"physical id\t: " + socket + "\n" +
			"core id\t\t: " + core + "\n" +
			"cpu MHz\t\t: 2500.000\n" +
			"flags\t\t: fpu vme de pse hypervisor\n"
	}
	var b strings.Builder
	processor := 0
	for socket := 0; socket < 2; socket++ {
		for core := 0; core < 2; core++ {
			for thread := 0; thread < 2; thread++ {
				b.WriteString(block(itoa(processor), itoa(socket), itoa(core)))
				b.WriteString("\n")
				processor++
			}
		}
	}
	model, vendor, sockets, cores, threads, hypervisor, maxMHz := parseCPUInfo(b.String())
	if model != "Intel(R) Xeon(R) Platinum 8269CY CPU @ 2.50GHz" {
		t.Fatalf("model = %q", model)
	}
	if vendor != "GenuineIntel" {
		t.Fatalf("vendor = %q", vendor)
	}
	if sockets != 2 || cores != 4 || threads != 8 {
		t.Fatalf("sockets/cores/threads = %d/%d/%d, want 2/4/8", sockets, cores, threads)
	}
	if !hypervisor {
		t.Fatal("the hypervisor flag was missed")
	}
	if maxMHz != 2500 {
		t.Fatalf("maxMHz = %d", maxMHz)
	}

	// aarch64 has no physical id: one socket, cores == threads
	arm := "processor\t: 0\nmodel name\t: Neoverse-N1\n\nprocessor\t: 1\nmodel name\t: Neoverse-N1\n"
	_, _, armSockets, armCores, armThreads, _, _ := parseCPUInfo(arm)
	if armSockets != 1 || armCores != 2 || armThreads != 2 {
		t.Fatalf("aarch64: %d/%d/%d", armSockets, armCores, armThreads)
	}
}

// TestParseMemInfo: kB becomes bytes, and MemAvailable missing falls back to
// free+cached+buffers like the kernel's own definition.
func TestParseMemInfo(t *testing.T) {
	mem := parseMemInfo("MemTotal:       65865776 kB\nMemFree:         1234 kB\n" +
		"MemAvailable:   43192048 kB\nBuffers:          100 kB\nCached:        19234567 kB\nSwapTotal:           0 kB\n")
	if mem["MemTotal"] != 65865776*1024 {
		t.Fatalf("MemTotal = %d", mem["MemTotal"])
	}
	if mem["MemAvailable"] != 43192048*1024 {
		t.Fatalf("MemAvailable = %d", mem["MemAvailable"])
	}
	old := parseMemInfo("MemTotal: 1000 kB\nMemFree: 100 kB\nBuffers: 50 kB\nCached: 200 kB\n")
	if got := old["MemFree"] + old["Cached"] + old["Buffers"]; got != 350*1024 {
		t.Fatalf("fallback available = %d", got)
	}
}

// TestParseLoadavg: the last field carries running/total, which is how the
// blocked count is recovered.
func TestParseLoadavg(t *testing.T) {
	load1, load5, load15, running, blocked, ok := parseLoadavg("0.52 0.58 0.59 3/1234 5678\n")
	if !ok {
		t.Fatal("parse failed")
	}
	if load1 != 0.52 || load5 != 0.58 || load15 != 0.59 {
		t.Fatalf("loads = %v %v %v", load1, load5, load15)
	}
	if running != 3 {
		t.Fatalf("running = %d", running)
	}
	if blocked != 1231 {
		t.Fatalf("blocked = %d, want total-running", blocked)
	}
	if _, _, _, _, _, ok := parseLoadavg("nonsense"); ok {
		t.Fatal("nonsense parsed as loadavg")
	}
}

// TestParseCPUList: the kernel writes cpu ranges as "0-3,8-11".
func TestParseCPUList(t *testing.T) {
	got := parseCPUList("0-2,5,7-8")
	want := []int{0, 1, 2, 5, 7, 8}
	if len(got) != len(want) {
		t.Fatalf("cpus = %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("cpus = %v, want %v", got, want)
		}
	}
}

// TestBlockDeviceOf: the report attributes io to the disk behind a mount, so the
// device name has to be derived from the mount source.
func TestBlockDeviceOf(t *testing.T) {
	cases := map[string]string{
		"/dev/vdb":            "vdb",
		"/dev/nvme0n1p1":      "nvme0n1",
		"/dev/sda1":           "sda",
		"/dev/mapper/vg-root": "vg-root",
		"overlay":             "",
		"tmpfs":               "",
		"nfsserver:/export":   "",
	}
	for source, want := range cases {
		if got := blockDeviceOf(source); got != want {
			t.Errorf("blockDeviceOf(%q) = %q, want %q", source, got, want)
		}
	}
}

// TestParseMounts: the mount table maps a mount point to its source and type.
func TestParseMounts(t *testing.T) {
	data := "/dev/vdb /work ext4 rw,relatime 0 0\noverlay / overlay rw,lowerdir=/a 0 0\n"
	mounts := parseMounts(data)
	if pair, ok := mounts["/work"]; !ok || pair[0] != "/dev/vdb" || pair[1] != "ext4" {
		t.Fatalf("/work = %v", mounts["/work"])
	}
	if pair, ok := mounts["/"]; !ok || pair[1] != "overlay" {
		t.Fatalf("/ = %v", mounts["/"])
	}
}

// TestCollectVirtEvidenceAlwaysExplains: a conclusion without evidence is not
// something a person should have to trust.
func TestCollectVirtEvidenceAlwaysExplains(t *testing.T) {
	virt, _ := collectVirt(nil)
	if virt.VM == "" || virt.Container == "" {
		t.Fatalf("virt = %+v", virt)
	}
	if len(virt.Evidence) == 0 {
		t.Fatal("no evidence recorded")
	}
}

// itoa keeps the cpu fixture readable.
func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	var digits []byte
	for v > 0 {
		digits = append([]byte{byte('0' + v%10)}, digits...)
		v /= 10
	}
	return string(digits)
}
