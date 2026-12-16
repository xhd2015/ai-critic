package toolinfo

import (
	"testing"
	"time"
)

// statLine renders a /proc/stat cpu line from the fields the report uses.
func statLine(name string, user, nice, system, idle, iowait, irq, softirq, steal int64) string {
	return name + " " + joinInts(user, nice, system, idle, iowait, irq, softirq, steal, 0, 0) + "\n"
}

func joinInts(values ...int64) string {
	out := ""
	for i, v := range values {
		if i > 0 {
			out += " "
		}
		out += itoa(int(v))
	}
	return out
}

// TestCPUUsageFrom: a busy window turns into percentages that add up, and the
// hottest core is the one that worked hardest.
func TestCPUUsageFrom(t *testing.T) {
	firstData := statLine("cpu", 100, 0, 100, 800, 0, 0, 0, 0) +
		statLine("cpu0", 50, 0, 50, 400, 0, 0, 0, 0) +
		statLine("cpu1", 50, 0, 50, 400, 0, 0, 0, 0)
	secondData := statLine("cpu", 200, 0, 150, 900, 50, 0, 0, 0) +
		statLine("cpu0", 60, 0, 60, 480, 0, 0, 0, 0) + // 120 busy of 150
		statLine("cpu1", 140, 0, 90, 420, 50, 0, 0, 0) // 280 busy of 300

	first := samplePoint{stat: parseProcStat(firstData)}
	second := samplePoint{stat: parseProcStat(secondData)}
	usage := cpuUsageFrom(first, second, 1.0)

	if usage.TotalPct <= 0 || usage.TotalPct >= 100 {
		t.Fatalf("total = %v", usage.TotalPct)
	}
	// 100 user + 50 system + 50 iowait busy, 100 idle: 300 ticks in the window.
	if usage.Breakdown["user"] != 33.3 {
		t.Fatalf("user = %v, want 33.3", usage.Breakdown["user"])
	}
	if usage.Breakdown["system"] != 16.7 || usage.Breakdown["iowait"] != 16.7 {
		t.Fatalf("breakdown = %v", usage.Breakdown)
	}
	if usage.Breakdown["idle"] != 33.3 {
		t.Fatalf("idle = %v, want 33.3", usage.Breakdown["idle"])
	}
	if usage.TotalPct != 66.7 {
		t.Fatalf("total = %v, want 100-idle", usage.TotalPct)
	}
	if len(usage.PerCorePct) != 2 {
		t.Fatalf("per core = %v", usage.PerCorePct)
	}
	if usage.PerCorePct[1] <= usage.PerCorePct[0] {
		t.Fatalf("cpu1 should be hottest: %v", usage.PerCorePct)
	}
}

// TestCPUUsageFromIdenticalSnapshots: two identical reads must not divide by
// zero (an idle machine sampled too fast).
func TestCPUUsageFromIdenticalSnapshots(t *testing.T) {
	data := statLine("cpu", 10, 0, 10, 80, 0, 0, 0, 0)
	point := samplePoint{stat: parseProcStat(data)}
	usage := cpuUsageFrom(point, point, 1.0)
	if usage.TotalPct != 0 || len(usage.Breakdown) != 0 {
		t.Fatalf("usage = %+v", usage)
	}
}

// TestParseDiskstatsAndIO: the counters of one device turn into iops, throughput,
// await and utilisation.
func TestParseDiskstatsAndIO(t *testing.T) {
	first := samplePoint{disk: parseDiskstats(
		"   8       0 vda 1000 0 8000 500 500 0 4000 300 0 800 1300\n" +
			"   8      16 vdb 2000 0 16000 900 100 0 800 60 0 960 1500\n")}
	second := samplePoint{disk: parseDiskstats(
		"   8       0 vda 1100 0 8800 550 500 0 4000 300 0 800 1300\n" +
			"   8      16 vdb 2400 0 24000 1300 300 0 1600 100 0 1400 2400\n")}

	info := ioFromMounts(first, second, 1.0, map[string][]string{"vdb": {"/work"}})
	if len(info.Devices) != 1 {
		t.Fatalf("devices = %+v, want only the mounted one", info.Devices)
	}
	device := info.Devices[0]
	if device.Name != "vdb" || len(device.Mounts) != 1 || device.Mounts[0] != "/work" {
		t.Fatalf("device = %+v", device)
	}
	if device.ReadIOPS != 400 || device.WriteIOPS != 200 {
		t.Fatalf("iops = %v/%v", device.ReadIOPS, device.WriteIOPS)
	}
	if device.ReadMBps != 4.1 || device.WriteMBps != 0.4 {
		t.Fatalf("throughput = %v/%v", device.ReadMBps, device.WriteMBps)
	}
	// (400ms read + 40ms write) / 600 io
	if device.AwaitMS != 0.7 {
		t.Fatalf("await = %v", device.AwaitMS)
	}
	if device.UtilPct != 44 {
		t.Fatalf("util = %v, want 440ms/1000ms", device.UtilPct)
	}
}

// TestParsePressure: PSI reports both "some" and "full" for io.
func TestParsePressure(t *testing.T) {
	pressure := parsePressure("some avg10=1.20 avg60=0.80 avg300=0.40 total=12345678\n" +
		"full avg10=0.40 avg60=0.20 avg300=0.10 total=4567890\n")
	if pressure == nil {
		t.Fatal("no pressure parsed")
	}
	if pressure.Some.Avg10 != 1.2 || pressure.Some.Avg60 != 0.8 || pressure.Some.Avg300 != 0.4 {
		t.Fatalf("some = %+v", pressure.Some)
	}
	if pressure.Some.TotalUS != 12345678 {
		t.Fatalf("total = %d", pressure.Some.TotalUS)
	}
	if pressure.Full == nil || pressure.Full.Avg10 != 0.4 {
		t.Fatalf("full = %+v", pressure.Full)
	}
	if parsePressure("") != nil {
		t.Fatal("an empty PSI file must yield nil, not a zero value")
	}
}

// TestParseCPUMax: cgroup v2 says "max" when the container has no cpu quota.
func TestParseCPUMax(t *testing.T) {
	if quota, period, ok := parseCPUMax("1600000 100000"); !ok || quota != 1600000 || period != 100000 {
		t.Fatalf("parsed %d/%d ok=%v", quota, period, ok)
	}
	if _, _, ok := parseCPUMax("max 100000"); ok {
		t.Fatal("an unlimited quota must not parse as a number")
	}
	if _, _, ok := parseCPUMax(""); ok {
		t.Fatal("an empty file must not parse")
	}
}

// TestParseVMStat: the page-fault and reclaim counters drive the io section.
func TestParseVMStat(t *testing.T) {
	vm := parseVMStat("pgmajfault 100\npgscan_direct 20\nnr_free_pages 12345\n")
	if vm["pgmajfault"] != 100 || vm["pgscan_direct"] != 20 {
		t.Fatalf("vm = %v", vm)
	}
}

// TestSampleLiveRefusesWithoutProcStat: a machine without /proc has no live
// metrics, and that must be an error the caller reports rather than zeros that
// look like an idle machine.
func TestSampleLiveRefusesWithoutProcStat(t *testing.T) {
	if statExists("/proc/stat") {
		t.Skip("this machine has /proc/stat")
	}
	if _, err := sampleLive(t.Context(), 10*time.Millisecond, 1); err == nil {
		t.Fatal("sampling without /proc/stat must fail")
	}
}

// TestProcCounts: the runnable and blocked counts come from /proc/stat, not from
// loadavg's "running/total" field.
func TestProcCounts(t *testing.T) {
	data := "cpu 1 2 3 4 5 6 7 8 9 10\nprocs_running 5\nprocs_blocked 2\n"
	running, blocked := procCounts(data)
	if running != 5 || blocked != 2 {
		t.Fatalf("running/blocked = %d/%d", running, blocked)
	}
}

// TestTrimDeviceMounts: a pod mounts twenty config files from the same disk, so
// the io line names only the mounts the disk section already showed.
func TestTrimDeviceMounts(t *testing.T) {
	info := IOInfo{Devices: []DeviceIO{{Name: "sda", Mounts: []string{
		"/data/lock", "/etc/hosts", "/etc/hostname", "/var/lib/lxcfs",
	}}}}
	trimDeviceMounts(&info, []DiskInfo{{Mount: "/"}})
	if len(info.Devices[0].Mounts) != 3 {
		t.Fatalf("mounts = %v, want two plus a +N marker", info.Devices[0].Mounts)
	}
	if info.Devices[0].Mounts[2] != "+2 more" {
		t.Fatalf("mounts = %v", info.Devices[0].Mounts)
	}
	reported := IOInfo{Devices: []DeviceIO{{Name: "sdb", Mounts: []string{
		"/data/lock", "/var/lib/lxcfs", "/etc/hosts",
	}}}}
	trimDeviceMounts(&reported, []DiskInfo{{Mount: "/var/lib/lxcfs"}})
	if len(reported.Devices[0].Mounts) != 1 || reported.Devices[0].Mounts[0] != "/var/lib/lxcfs" {
		t.Fatalf("a reported mount must be kept alone: %v", reported.Devices[0].Mounts)
	}
}

// TestMemUsageLineAndDetails: the text form names the container budget, which is
// the number that actually stops a build.
func TestMemUsageLineAndDetails(t *testing.T) {
	mem := MemoryInfo{
		TotalBytes: 64 * 1024 * 1024 * 1024, AvailableBytes: 32 * 1024 * 1024 * 1024,
		UsedBytes: 32 * 1024 * 1024 * 1024, UsedPct: 50,
		Breakdown: map[string]int64{"cached": 1024, "buffers": 0, "slab": 0},
		Usage: &MemoryUsage{Cgroup: &CgroupMemoryUsage{
			CurrentBytes: 16 * 1024 * 1024 * 1024, MaxBytes: 48 * 1024 * 1024 * 1024, UsedPct: 33.3,
			AnonBytes: 512 * 1024 * 1024, FileBytes: 15 * 1024 * 1024 * 1024,
		}, Reclaim: ReclaimInfo{PgscanPerS: 12}},
	}
	line := memUsageLine(mem)
	if line == "" {
		t.Fatal("no memory line")
	}
	details := memUsageDetails(mem, CgroupInfo{})
	joined := ""
	for _, d := range details {
		joined += d + "\n"
	}
	// The page-cache split is what stops "used" from reading like pressure.
	for _, want := range []string{"cgroup 16.0 GiB / 48.0 GiB", "anon 512.0 MiB", "file 15.0 GiB (reclaimable)", "reclaim 12 pg/s"} {
		if !contains(joined, want) {
			t.Fatalf("details missing %q:\n%s", want, joined)
		}
	}
}

func contains(haystack, needle string) bool {
	return len(haystack) >= len(needle) && (func() bool {
		for i := 0; i+len(needle) <= len(haystack); i++ {
			if haystack[i:i+len(needle)] == needle {
				return true
			}
		}
		return false
	})()
}
