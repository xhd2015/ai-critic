package toolinfo

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/xhd2015/ai-critic/server/streaming/progress"
)

// OSInfoOptions is what `remote-agent tools os-info` can ask for.
type OSInfoOptions struct {
	IntervalMS int // sampling window for the live sections; 0 = static only
	Samples    int // windows to average over
}

// OSInfoDoc is the machine image `tools os-info --json` prints.
type OSInfoDoc struct {
	Schema      int             `json:"schema"`
	Kind        string          `json:"kind"`
	CollectedAt string          `json:"collected_at"`
	Collector   OSInfoCollector `json:"collector"`
	Host        OSInfoHost      `json:"host"`
	OS          OSInfoOS        `json:"os"`
	Kernel      OSInfoKernel    `json:"kernel"`
	Virt        OSInfoVirt      `json:"virt"`
	CPU         CPUInfo         `json:"cpu"`
	Memory      MemoryInfo      `json:"memory"`
	IO          IOInfo          `json:"io"`
	Disk        []DiskInfo      `json:"disk,omitempty"`
	Network     []NetInfo       `json:"network,omitempty"`
	Routing     RoutingInfo     `json:"routing"`
	Cgroup      CgroupInfo      `json:"cgroup"`
	Limits      LimitsInfo      `json:"limits"`
	Time        TimeInfo        `json:"time"`
	Work        WorkInfo        `json:"work"`
	Notes       []string        `json:"notes,omitempty"`
}

// OSInfoCollector says who collected and with which sampling window.
type OSInfoCollector struct {
	UID        int   `json:"uid"`
	IntervalMS int   `json:"interval_ms"`
	Samples    int   `json:"samples"`
	DurationMS int64 `json:"duration_ms"`
}

// OSInfoHost is identity and boot facts.
type OSInfoHost struct {
	Hostname  string `json:"hostname"`
	MachineID string `json:"machine_id,omitempty"`
	BootID    string `json:"boot_id,omitempty"`
	Timezone  string `json:"timezone,omitempty"`
}

// OSInfoOS is the distribution.
type OSInfoOS struct {
	Pretty      string `json:"pretty"`
	ID          string `json:"id"`
	VersionID   string `json:"version_id"`
	IDLike      string `json:"id_like,omitempty"`
	GLibc       string `json:"glibc,omitempty"`
	PkgManager  string `json:"pkg_manager,omitempty"`
	ProductUUID string `json:"product_uuid,omitempty"`
}

// OSInfoKernel is the running kernel.
type OSInfoKernel struct {
	Release  string `json:"release"`
	Arch     string `json:"arch"`
	Cmdline  string `json:"cmdline,omitempty"`
	BootTime string `json:"boot_time,omitempty"`
}

// OSInfoVirt says whether this is a VM, a container, or both, and why.
type OSInfoVirt struct {
	VM           string   `json:"vm"` // kvm | vmware | vbox | hyperv | xen | none | unknown
	VMVendor     string   `json:"vm_vendor,omitempty"`
	Container    string   `json:"container"` // docker | containerd | podman | lxc | none | unknown
	Orchestrator string   `json:"orchestrator,omitempty"`
	Evidence     []string `json:"evidence"`
}

// defaultInterval is the sampling window when the caller does not choose one.
const defaultInterval = time.Second

// OSInfoStream collects the machine image, streaming every finished section.
func OSInfoStream(pw *progress.Writer, opts OSInfoOptions) error {
	doc, err := osInfoRun(pw, opts, true)
	if err != nil {
		return err
	}
	return pw.EmitDone(map[string]any{"document": doc})
}

// osInfoRun collects the machine image and leaves the closing frame to its
// caller, so `info all` can stream several parts and close once.
func osInfoRun(pw *progress.Writer, opts OSInfoOptions, emitState bool) (OSInfoDoc, error) {
	start := time.Now()
	ctx := context.Background()
	// The request body sends -1 when --interval was not given, so an explicit
	// "--interval 0" keeps its meaning: static sections only.
	interval := defaultInterval
	switch {
	case opts.IntervalMS < 0:
		interval = defaultInterval
	case opts.IntervalMS == 0:
		interval = 0
	default:
		interval = time.Duration(opts.IntervalMS) * time.Millisecond
	}
	samples := opts.Samples
	if samples <= 0 {
		samples = 1
	}

	doc := OSInfoDoc{
		Schema: 1, Kind: "os.info", CollectedAt: start.Format(time.RFC3339),
		Collector: OSInfoCollector{UID: os.Getuid(), IntervalMS: int(interval.Milliseconds()), Samples: samples},
	}

	// --- static sections: fast, and useful on their own ---------------------
	doc.Host = collectHost()
	if err := emit(pw, "host", "%s  machine-id %s  %s  uptime %s",
		doc.Host.Hostname, shortID(doc.Host.MachineID), firstNonEmpty(doc.Host.Timezone, "-"),
		uptimeText()); err != nil {
		return doc, err
	}

	doc.OS = collectOS()
	if err := emit(pw, "os", "%s  (%s, ID_LIKE=%s)  glibc %s  %s",
		doc.OS.Pretty, doc.OS.ID, firstNonEmpty(doc.OS.IDLike, "-"),
		firstNonEmpty(doc.OS.GLibc, "?"), firstNonEmpty(doc.OS.PkgManager, "?")); err != nil {
		return doc, err
	}

	doc.Kernel = collectKernel()
	if err := emit(pw, "kernel", "%s  %s  boot %s",
		doc.Kernel.Release, doc.Kernel.Arch, firstNonEmpty(doc.Kernel.BootTime, "?")); err != nil {
		return doc, err
	}

	doc.Virt, doc.Notes = collectVirt(doc.Notes)
	if err := emit(pw, "virt", "vm=%s%s  container=%s%s",
		doc.Virt.VM, vendorSuffix(doc.Virt.VMVendor), doc.Virt.Container, orchestratorSuffix(doc.Virt.Orchestrator)); err != nil {
		return doc, err
	}
	if len(doc.Virt.Evidence) > 0 {
		_ = emitIndent(pw, "evidence: %s", strings.Join(doc.Virt.Evidence, " · "))
	}

	doc.CPU = collectCPUStatic()
	if err := emit(pw, "cpu", "%s  ×%d thread(s), %d core × %d socket%s",
		firstNonEmpty(doc.CPU.Model, "unknown cpu"), doc.CPU.Threads, doc.CPU.Cores, doc.CPU.Sockets,
		mhzSuffix(doc.CPU.MaxMHz)); err != nil {
		return doc, err
	}

	doc.Memory = collectMemoryStatic()
	if err := emit(pw, "memory", "%s total%s", humanBytes(doc.Memory.TotalBytes), modulesSuffix(doc.Memory)); err != nil {
		return doc, err
	}

	doc.Disk = collectDisk()
	for i, d := range doc.Disk {
		if i == 0 {
			_ = emit(pw, "disk", "%s", diskLine(d))
			continue
		}
		_ = emitIndent(pw, "%s", diskLine(d))
	}

	doc.Network, doc.Routing = collectNetwork()
	for i, n := range doc.Network {
		if i == 0 {
			_ = emit(pw, "network", "%s", netLine(n))
			continue
		}
		_ = emitIndent(pw, "%s", netLine(n))
	}
	if doc.Routing.Gateway != "" || len(doc.Routing.DNS) > 0 {
		_ = emitIndent(pw, "gateway %s   dns %s",
			firstNonEmpty(doc.Routing.Gateway, "-"), firstNonEmpty(strings.Join(doc.Routing.DNS, ", "), "-"))
	}

	doc.Limits = collectLimits()
	if err := emit(pw, "limits", "nofile %d/%d  file-max %d  somaxconn %d  selinux=%s",
		doc.Limits.Nofile.Soft, doc.Limits.Nofile.Hard, doc.Limits.FileMax, doc.Limits.Somaxconn,
		firstNonEmpty(doc.Limits.SELinux, "unknown")); err != nil {
		return doc, err
	}

	doc.Cgroup = collectCgroupLimits()
	if err := emit(pw, "cgroup", "v%d  memory.max %s  cpu.max %s  pids.max %s",
		doc.Cgroup.Version, cgroupLimitText(doc.Cgroup.MemoryMax),
		firstNonEmpty(doc.Cgroup.CPUMax, "-"), cgroupLimitText(doc.Cgroup.PidsMax)); err != nil {
		return doc, err
	}

	doc.Work = collectWork()
	if doc.Work.Repos > 0 || len(doc.Work.Users) > 0 {
		_ = emit(pw, "work", "%d repo cache(s), %d user home(s)", doc.Work.Repos, len(doc.Work.Users))
	}

	doc.Time = collectTime()
	_ = doc.Time // printed with the live sections, where it is most useful

	// --- live sections: one sampling window (or more) -----------------------
	if interval <= 0 {
		doc.Collector.DurationMS = time.Since(start).Milliseconds()
		if emitState {
			if err := emit(pw, "state", "collected in %s  (live metrics skipped: --interval 0)",
				durationText(time.Since(start))); err != nil {
				return doc, err
			}
		}
		return doc, nil
	}

	live, err := sampleLive(ctx, interval, samples)
	if err != nil {
		if err := emitWarn(pw, "live metrics unavailable: %v", err); err != nil {
			return doc, err
		}
	} else {
		doc.CPU.Usage = live.CPU
		doc.Memory.Usage = live.Memory
		doc.IO = live.IO
		trimDeviceMounts(&doc.IO, doc.Disk)
		doc.Time = live.Time

		if err := emit(pw, "cpu-use", "%s", cpuUsageLine(doc.CPU.Usage)); err != nil {
			return doc, err
		}
		for _, line := range cpuUsageDetails(doc.CPU.Usage, doc.Time) {
			_ = emitIndent(pw, "%s", line)
		}
		_ = emit(pw, "mem-use", "%s", memUsageLine(doc.Memory))
		for _, line := range memUsageDetails(doc.Memory, doc.Cgroup) {
			_ = emitIndent(pw, "%s", line)
		}
		for i, line := range ioLines(doc.IO) {
			label := ""
			if i == 0 {
				label = "io"
			}
			_ = emit(pw, label, "%s", line)
		}
	}

	doc.Collector.DurationMS = time.Since(start).Milliseconds()
	if emitState {
		if err := emit(pw, "state", "collected in %s", durationText(time.Since(start))); err != nil {
			return doc, err
		}
	}
	return doc, nil
}

// trimDeviceMounts keeps the mounts a reader cares about: the ones reported in
// the disk section, or the first two when a device backs nothing else (a pod
// mounts twenty config files from the same disk, which is noise here).
func trimDeviceMounts(info *IOInfo, disks []DiskInfo) {
	reported := map[string]bool{}
	for _, d := range disks {
		reported[d.Mount] = true
	}
	for i := range info.Devices {
		var kept []string
		for _, mount := range info.Devices[i].Mounts {
			if reported[mount] {
				kept = append(kept, mount)
			}
		}
		if len(kept) == 0 && len(info.Devices[i].Mounts) > 0 {
			kept = info.Devices[i].Mounts
			if len(kept) > 2 {
				kept = append(kept[:2], fmt.Sprintf("+%d more", len(info.Devices[i].Mounts)-2))
			}
		}
		info.Devices[i].Mounts = kept
	}
}

// hostFacts is the machine context the tool inventory prints at the top.
func hostFacts(ctx context.Context) CollectHost {
	distro := collectOS()
	kernel := collectKernel()
	host, _ := osHostnameSafe()
	return CollectHost{Hostname: host, OS: distro.Pretty, Kernel: kernel.Release, Arch: kernel.Arch}
}

func osHostnameSafe() (string, error) { return os.Hostname() }

func collectHost() OSInfoHost {
	host, _ := os.Hostname()
	return OSInfoHost{
		Hostname:  host,
		MachineID: readTrimmed("/etc/machine-id"),
		BootID:    readTrimmed("/proc/sys/kernel/random/boot_id"),
		Timezone:  firstNonEmpty(readTrimmed("/etc/timezone"), os.Getenv("TZ"), "UTC"),
	}
}

// parseOSRelease reads the os-release key/value format.
func parseOSRelease(data string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		out[key] = strings.Trim(value, `"'`)
	}
	return out
}

func collectOS() OSInfoOS {
	release := parseOSRelease(readFileString("/etc/os-release"))
	if release["PRETTY_NAME"] == "" {
		release = parseOSRelease(readFileString("/usr/lib/os-release"))
	}
	info := OSInfoOS{
		Pretty:      firstNonEmpty(release["PRETTY_NAME"], release["NAME"], "unknown"),
		ID:          release["ID"],
		VersionID:   release["VERSION_ID"],
		IDLike:      release["ID_LIKE"],
		GLibc:       glibcVersion(),
		PkgManager:  detectPkgManager(),
		ProductUUID: readTrimmed("/sys/devices/virtual/dmi/id/product_uuid"),
	}
	return info
}

func collectKernel() OSInfoKernel {
	release, arch := unameFields()
	return OSInfoKernel{
		Release:  release,
		Arch:     arch,
		Cmdline:  readTrimmed("/proc/cmdline"),
		BootTime: bootTime(),
	}
}

func detectPkgManager() string {
	for _, name := range []string{"rpm", "dpkg"} {
		if pathExists("/usr/bin/"+name) || pathExists("/bin/"+name) {
			return name
		}
	}
	return ""
}

// glibcVersion avoids ldd/getconf where it can: the distributor records it in
// the os-release notes only sometimes, so read it from the loader's own version
// definition when the file is there.
func glibcVersion() string {
	for _, path := range []string{
		"/lib/x86_64-linux-gnu/libc.so.6", "/lib64/libc.so.6", "/lib/aarch64-linux-gnu/libc.so.6",
	} {
		if data, err := os.ReadFile(path); err == nil {
			if v := glibcFromLibc(data); v != "" {
				return v
			}
		}
	}
	if data, err := os.ReadFile("/usr/include/gnu/libc-version.h"); err == nil {
		if m := parseGlibcHeader(string(data)); m != "" {
			return m
		}
	}
	return ""
}

func readTrimmed(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func readFileString(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(data)
}

func pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	if id == "" {
		return "-"
	}
	return id
}

func vendorSuffix(vendor string) string {
	if vendor == "" {
		return ""
	}
	return " (" + vendor + ")"
}

func orchestratorSuffix(o string) string {
	if o == "" {
		return ""
	}
	return "  orchestrator=" + o
}

func mhzSuffix(mhz int) string {
	if mhz <= 0 {
		return ""
	}
	return fmt.Sprintf("  max %.2fGHz", float64(mhz)/1000)
}

func modulesSuffix(m MemoryInfo) string {
	if len(m.Modules) == 0 {
		if m.ModulesNote != "" {
			return "   modules: unavailable (" + m.ModulesNote + ")"
		}
		return ""
	}
	var parts []string
	for _, mod := range m.Modules {
		parts = append(parts, fmt.Sprintf("%s %s @%dMHz", mod.Manufacturer, mod.PartNumber, mod.SpeedMHz))
	}
	return "   modules: " + strings.Join(parts, " · ")
}

// diskLine renders one mount: where it is, how full, and what backs it.
func diskLine(d DiskInfo) string {
	return fmt.Sprintf("%-10s %s (%d%% used) %s%s", d.Mount, humanBytes(d.SizeBytes), d.UsedPct, d.FS, deviceSuffix(d))
}

// netLine renders one interface.
func netLine(n NetInfo) string {
	return fmt.Sprintf("%-8s %s  mtu %d  %s", n.Name, firstNonEmpty(n.MAC, "-"), n.MTU,
		firstNonEmpty(strings.Join(n.Addrs, " · "), "-"))
}

func deviceSuffix(d DiskInfo) string {
	if d.Device == "" {
		return ""
	}
	extra := " " + d.Device
	if d.Model != "" {
		extra += " " + d.Model
	}
	if d.Rotational != nil && !*d.Rotational {
		extra += " ssd"
	}
	return extra
}

func cgroupLimitText(v int64) string {
	if v <= 0 {
		return "unlimited"
	}
	return humanBytes(v)
}

func uptimeText() string {
	data := readTrimmed("/proc/uptime")
	fields := strings.Fields(data)
	if len(fields) == 0 {
		return "-"
	}
	secs, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return "-"
	}
	d := time.Duration(secs) * time.Second
	days := int(d.Hours()) / 24
	hours := int(d.Hours()) % 24
	mins := int(d.Minutes()) % 60
	if days > 0 {
		return fmt.Sprintf("%dd %dh %dm", days, hours, mins)
	}
	return fmt.Sprintf("%dh %dm", hours, mins)
}
