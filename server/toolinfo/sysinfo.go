package toolinfo

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// CPUInfo is the processor: what it is, and (with a sampling window) how busy.
type CPUInfo struct {
	Model     string    `json:"model,omitempty"`
	Vendor    string    `json:"vendor,omitempty"`
	Sockets   int       `json:"sockets"`
	Cores     int       `json:"cores"`
	Threads   int       `json:"threads"`
	MaxMHz    int       `json:"max_mhz,omitempty"`
	Cache     CacheInfo `json:"cache,omitempty"`
	NUMA      [][]int   `json:"numa,omitempty"`
	Usage     *CPUUsage `json:"usage,omitempty"`
	ModelHint string    `json:"model_hint,omitempty"`
}

// CacheInfo is the CPU cache sizes in KiB.
type CacheInfo struct {
	L2KB int `json:"l2_kb,omitempty"`
	L3KB int `json:"l3_kb,omitempty"`
}

// CPUUsage is one sampling window of processor activity.
type CPUUsage struct {
	IntervalMS int                `json:"interval_ms"`
	TotalPct   float64            `json:"total_pct"`
	Breakdown  map[string]float64 `json:"breakdown_pct"`
	PerCorePct []float64          `json:"per_core_pct,omitempty"`
	Load       map[string]float64 `json:"load"`
	Running    int                `json:"procs_running"`
	Blocked    int                `json:"procs_blocked"`
	Cgroup     *CgroupCPUUsage    `json:"cgroup,omitempty"`
}

// CgroupCPUUsage is what the container was allowed to use, and what it used.
type CgroupCPUUsage struct {
	UsageCores  float64 `json:"usage_cores"`
	QuotaCores  float64 `json:"quota_cores,omitempty"` // 0 means unlimited
	PctOfQuota  float64 `json:"pct_of_quota,omitempty"`
	NrThrottled int64   `json:"nr_throttled,omitempty"`
	ThrottledUS int64   `json:"throttled_usec,omitempty"`
}

// MemoryInfo is physical and container memory.
type MemoryInfo struct {
	TotalBytes     int64            `json:"total_bytes"`
	AvailableBytes int64            `json:"available_bytes"`
	UsedBytes      int64            `json:"used_bytes"`
	UsedPct        float64          `json:"used_pct"`
	SwapTotalBytes int64            `json:"swap_total_bytes"`
	SwapUsedPct    float64          `json:"swap_used_pct"`
	Breakdown      map[string]int64 `json:"breakdown,omitempty"`
	Modules        []MemoryModule   `json:"modules,omitempty"`
	ModulesNote    string           `json:"modules_note,omitempty"`
	Usage          *MemoryUsage     `json:"usage,omitempty"`
}

// MemoryModule is one DIMM found through SMBIOS.
type MemoryModule struct {
	Manufacturer string `json:"manufacturer,omitempty"`
	PartNumber   string `json:"part_number,omitempty"`
	SizeBytes    int64  `json:"size_bytes"`
	SpeedMHz     int    `json:"speed_mhz,omitempty"`
	Type         string `json:"type,omitempty"`
}

// MemoryUsage is the live side of memory: container usage and reclaim.
type MemoryUsage struct {
	Cgroup  *CgroupMemoryUsage `json:"cgroup,omitempty"`
	Reclaim ReclaimInfo        `json:"reclaim"`
}

// CgroupMemoryUsage is the container's memory budget and usage.
type CgroupMemoryUsage struct {
	CurrentBytes int64   `json:"current_bytes"`
	MaxBytes     int64   `json:"max_bytes"`
	UsedPct      float64 `json:"used_pct"`
	AnonBytes    int64   `json:"anon_bytes,omitempty"`
	FileBytes    int64   `json:"file_bytes,omitempty"`
	InactiveFile int64   `json:"inactive_file_bytes,omitempty"`
}

// ReclaimInfo is page reclaim during the window.
type ReclaimInfo struct {
	PgscanPerS  float64 `json:"pgscan_per_s"`
	PgstealPerS float64 `json:"pgsteal_per_s"`
}

// IOInfo is pressure and throughput: the part people mean by "the pod is slow".
type IOInfo struct {
	Pressure PressureSet    `json:"pressure"`
	Devices  []DeviceIO     `json:"devices,omitempty"`
	Cgroup   *CgroupIOUsage `json:"cgroup,omitempty"`
	Faults   FaultInfo      `json:"faults"`
}

// PressureSet is PSI for io, cpu and memory.
type PressureSet struct {
	IO     *Pressure `json:"io,omitempty"`
	CPU    *Pressure `json:"cpu,omitempty"`
	Memory *Pressure `json:"memory,omitempty"`
}

// Pressure is one PSI resource: how long tasks were stalled.
type Pressure struct {
	Some PressureLine  `json:"some"`
	Full *PressureLine `json:"full,omitempty"`
}

// PressureLine is the PSI percentages and the monotonic total.
type PressureLine struct {
	Avg10   float64 `json:"avg10"`
	Avg60   float64 `json:"avg60"`
	Avg300  float64 `json:"avg300"`
	TotalUS int64   `json:"total_us"`
}

// DeviceIO is one block device's throughput during the window.
type DeviceIO struct {
	Name       string   `json:"name"`
	Mounts     []string `json:"mounts,omitempty"`
	Model      string   `json:"model,omitempty"`
	Rotational *bool    `json:"rotational,omitempty"`
	ReadIOPS   float64  `json:"read_iops"`
	WriteIOPS  float64  `json:"write_iops"`
	ReadMBps   float64  `json:"read_mbps"`
	WriteMBps  float64  `json:"write_mbps"`
	AwaitMS    float64  `json:"await_ms"`
	UtilPct    float64  `json:"util_pct"`
}

// CgroupIOUsage is the container's io during the window.
type CgroupIOUsage struct {
	ReadBytes  int64     `json:"read_bytes"`
	WriteBytes int64     `json:"write_bytes"`
	IOs        int64     `json:"ios"`
	Pressure   *Pressure `json:"pressure,omitempty"`
}

// FaultInfo is page-fault pressure during the window.
type FaultInfo struct {
	MajfltPerS       float64 `json:"majflt_per_s"`
	PgscanDirectPerS float64 `json:"pgscan_direct_per_s"`
}

// DiskInfo is one mount worth reporting.
type DiskInfo struct {
	Mount      string `json:"mount"`
	FS         string `json:"fs"`
	Device     string `json:"device,omitempty"`
	Model      string `json:"model,omitempty"`
	Rotational *bool  `json:"rotational,omitempty"`
	SizeBytes  int64  `json:"size_bytes"`
	UsedBytes  int64  `json:"used_bytes"`
	UsedPct    int    `json:"used_pct"`
}

// NetInfo is one interface.
type NetInfo struct {
	Name  string   `json:"name"`
	MAC   string   `json:"mac,omitempty"`
	MTU   int      `json:"mtu"`
	Addrs []string `json:"addrs,omitempty"`
}

// RoutingInfo is the default route and resolvers.
type RoutingInfo struct {
	Gateway string   `json:"gateway,omitempty"`
	DNS     []string `json:"dns,omitempty"`
}

// CgroupInfo is the container's limits.
type CgroupInfo struct {
	Version     int    `json:"version"`
	MemoryMax   int64  `json:"memory_max"`
	CPUMax      string `json:"cpu_max,omitempty"`
	PidsMax     int64  `json:"pids_max"`
	PidsCurrent int64  `json:"pids_current"`
}

// LimitsInfo is the process limits that a build or a test run trips over.
type LimitsInfo struct {
	Nofile     RlimitInfo `json:"nofile"`
	FileMax    int64      `json:"file_max"`
	Somaxconn  int64      `json:"somaxconn"`
	Overcommit int64      `json:"overcommit_memory"`
	SELinux    string     `json:"selinux,omitempty"`
	AppArmor   string     `json:"apparmor,omitempty"`
}

// RlimitInfo is one soft/hard pair.
type RlimitInfo struct {
	Soft int64 `json:"soft"`
	Hard int64 `json:"hard"`
}

// TimeInfo is clock and load.
type TimeInfo struct {
	Now     string             `json:"now"`
	UptimeS int64              `json:"uptime_s"`
	Load    map[string]float64 `json:"load"`
}

// WorkInfo is the pod layout, in one glance.
type WorkInfo struct {
	Repos int        `json:"repos"`
	Users []WorkUser `json:"users,omitempty"`
}

// WorkUser is one per-user checkout root.
type WorkUser struct {
	Name      string `json:"name"`
	HomeBytes int64  `json:"home_bytes,omitempty"`
}

// --- static collectors ------------------------------------------------------

// parseCPUInfo reads /proc/cpuinfo into the shape the report needs: one model
// name, the socket/core counts, and the hypervisor flag if it is there.
func parseCPUInfo(data string) (model, vendor string, sockets, cores, threads int, hypervisor bool, maxMHz int) {
	type physicalCore struct{ socket, core string }
	seenCore := map[physicalCore]bool{}
	seenSocket := map[string]bool{}
	coresPerSocket := 0
	for _, block := range strings.Split(strings.TrimSpace(data), "\n\n") {
		if strings.TrimSpace(block) == "" {
			continue
		}
		fields := map[string]string{}
		for _, line := range strings.Split(block, "\n") {
			key, value, ok := strings.Cut(line, ":")
			if !ok {
				continue
			}
			fields[strings.TrimSpace(key)] = strings.TrimSpace(value)
		}
		if _, ok := fields["processor"]; !ok {
			continue // the trailing summary block on x86 carries no processor id
		}
		threads++
		if model == "" {
			model = fields["model name"]
			vendor = fields["vendor_id"]
		}
		if mhz, err := strconv.ParseFloat(fields["cpu MHz"], 64); err == nil && int(mhz) > maxMHz {
			maxMHz = int(mhz)
		}
		if strings.Contains(fields["flags"], "hypervisor") {
			hypervisor = true
		}
		if declared, err := strconv.Atoi(fields["cpu cores"]); err == nil && declared > coresPerSocket {
			coresPerSocket = declared
		}
		socket := fields["physical id"]
		core := fields["core id"]
		if socket == "" && core == "" {
			// aarch64: no sockets, one core per processor entry of "cpu cores"
			continue
		}
		seenSocket[socket] = true
		seenCore[physicalCore{socket: socket, core: core}] = true
	}
	sockets = len(seenSocket)
	// The kernel states cores per socket, which stays right when the topology
	// hides thread siblings (containers often do).
	if coresPerSocket > 0 && sockets > 0 {
		cores = coresPerSocket * sockets
	} else {
		cores = len(seenCore)
	}
	if cores == 0 || cores > threads {
		cores = threads
	}
	if sockets == 0 {
		sockets = 1
	}
	return model, vendor, sockets, cores, threads, hypervisor, maxMHz
}

func collectCPUStatic() CPUInfo {
	model, vendor, sockets, cores, threads, _, maxMHz := parseCPUInfo(readFileString("/proc/cpuinfo"))
	if maxMHz == 0 {
		if mhz, err := strconv.Atoi(readTrimmed("/sys/devices/system/cpu/cpu0/cpufreq/scaling_max_freq")); err == nil {
			maxMHz = mhz / 1000
		}
	}
	info := CPUInfo{
		Model: model, Vendor: vendor, Sockets: sockets, Cores: cores, Threads: threads, MaxMHz: maxMHz,
		Cache: CacheInfo{L2KB: cacheSizeKB("index2"), L3KB: cacheSizeKB("index3")},
		NUMA:  numaNodes(),
	}
	if strings.Contains(readFileString("/proc/cpuinfo"), "hypervisor") {
		info.ModelHint = "virtualized"
	}
	return info
}

var cacheSizePattern = regexp.MustCompile(`^(\d+)([KMG])$`)

func cacheSizeKB(index string) int {
	raw := readTrimmed(filepath.Join("/sys/devices/system/cpu/cpu0/cache", index, "size"))
	m := cacheSizePattern.FindStringSubmatch(raw)
	if m == nil {
		return 0
	}
	value, _ := strconv.Atoi(m[1])
	switch m[2] {
	case "M":
		return value * 1024
	case "G":
		return value * 1024 * 1024
	}
	return value
}

func numaNodes() [][]int {
	matches, _ := filepath.Glob("/sys/devices/system/node/node[0-9]*/cpulist")
	if len(matches) < 2 {
		return nil
	}
	sort.Strings(matches)
	var out [][]int
	for _, path := range matches {
		cpus := parseCPUList(readTrimmed(path))
		if len(cpus) > 0 {
			out = append(out, cpus)
		}
	}
	return out
}

// parseCPUList expands the kernel's "0-3,8-11" cpu list notation.
func parseCPUList(s string) []int {
	var out []int
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if low, high, ok := strings.Cut(part, "-"); ok {
			l, err1 := strconv.Atoi(strings.TrimSpace(low))
			h, err2 := strconv.Atoi(strings.TrimSpace(high))
			if err1 != nil || err2 != nil {
				continue
			}
			for i := l; i <= h; i++ {
				out = append(out, i)
			}
			continue
		}
		if v, err := strconv.Atoi(part); err == nil {
			out = append(out, v)
		}
	}
	return out
}

// parseMemInfo reads /proc/meminfo into bytes.
func parseMemInfo(data string) map[string]int64 {
	out := map[string]int64{}
	for _, line := range strings.Split(data, "\n") {
		key, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		value, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil {
			continue
		}
		if len(fields) > 1 && strings.EqualFold(fields[1], "kB") {
			value *= 1024
		}
		out[strings.TrimSpace(key)] = value
	}
	return out
}

func collectMemoryStatic() MemoryInfo {
	mem := parseMemInfo(readFileString("/proc/meminfo"))
	info := MemoryInfo{
		TotalBytes:     mem["MemTotal"],
		AvailableBytes: mem["MemAvailable"],
		SwapTotalBytes: mem["SwapTotal"],
		Breakdown: map[string]int64{
			"cached":  mem["Cached"],
			"buffers": mem["Buffers"],
			"slab":    mem["Slab"],
		},
	}
	if info.AvailableBytes == 0 {
		// Kernels before 3.14 have no MemAvailable: approximate what it means.
		info.AvailableBytes = mem["MemFree"] + mem["Cached"] + mem["Buffers"]
	}
	info.UsedBytes = info.TotalBytes - info.AvailableBytes
	if info.TotalBytes > 0 {
		info.UsedPct = round1(float64(info.UsedBytes) / float64(info.TotalBytes) * 100)
	}
	if swapUsed := mem["SwapTotal"] - mem["SwapFree"]; mem["SwapTotal"] > 0 {
		info.SwapUsedPct = round1(float64(swapUsed) / float64(mem["SwapTotal"]) * 100)
	}
	info.Modules, info.ModulesNote = smbiosModules()
	return info
}

func collectDisk() []DiskInfo {
	mounts := parseMounts(readFileString("/proc/mounts"))
	var out []DiskInfo
	for _, want := range []string{"/", "/work", "/tmp", "/root"} {
		if !pathExists(want) {
			continue
		}
		src, fs, ok := mountFor(want, mounts)
		if !ok {
			continue
		}
		var stat syscall.Statfs_t
		if err := syscall.Statfs(want, &stat); err != nil {
			continue
		}
		size := int64(stat.Blocks) * int64(stat.Bsize)
		free := int64(stat.Bavail) * int64(stat.Bsize)
		info := DiskInfo{Mount: want, FS: fs, SizeBytes: size, UsedBytes: size - free}
		if size > 0 {
			info.UsedPct = int(round1(float64(info.UsedBytes) / float64(size) * 100))
		}
		if dev := blockDeviceOf(src); dev != "" {
			info.Device = dev
			info.Model = readTrimmed(filepath.Join("/sys/block", dev, "device/model"))
			if rot := readTrimmed(filepath.Join("/sys/block", dev, "queue/rotational")); rot == "0" || rot == "1" {
				ssd := rot == "0"
				info.Rotational = &ssd
			}
		}
		out = append(out, info)
	}
	return out
}

// mountFor finds the mount a path lives on: the longest mount point that is a
// prefix of it. A container often has a single overlay root, so /work is not its
// own mount and only this lookup knows that.
func mountFor(path string, mounts map[string][2]string) (source, fs string, ok bool) {
	best := ""
	for point := range mounts {
		if point == path || strings.HasPrefix(path, strings.TrimSuffix(point, "/")+"/") {
			if len(point) > len(best) {
				best = point
			}
		}
	}
	if best == "" {
		return "", "", false
	}
	pair := mounts[best]
	return pair[0], pair[1], true
}

// parseMounts maps mount point to (source, fstype).
func parseMounts(data string) map[string][2]string {
	out := map[string][2]string{}
	for _, line := range strings.Split(data, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		out[fields[1]] = [2]string{fields[0], fields[2]}
	}
	// /proc/mounts is a map of the last mount over a point, which is what we want.
	return out
}

func blockDeviceOf(source string) string {
	if !strings.HasPrefix(source, "/dev/") {
		return "" // overlay, tmpfs, nfs: no block device to measure
	}
	name := strings.TrimPrefix(source, "/dev/")
	name = strings.TrimPrefix(name, "mapper/")
	name = filepath.Base(name)
	if strings.HasPrefix(name, "nvme") {
		// nvme0n1p1 -> nvme0n1
		if i := strings.Index(name, "p"); i > 0 {
			suffix := name[i+1:]
			if _, err := strconv.Atoi(suffix); err == nil {
				return name[:i]
			}
		}
		return name
	}
	trimmed := strings.TrimRight(name, "0123456789")
	if trimmed != "" {
		return trimmed
	}
	return name
}

func collectNetwork() ([]NetInfo, RoutingInfo) {
	ifaces, _ := net.Interfaces()
	var out []NetInfo
	for _, iface := range ifaces {
		info := NetInfo{Name: iface.Name, MAC: iface.HardwareAddr.String(), MTU: iface.MTU}
		addrs, _ := iface.Addrs()
		for _, addr := range addrs {
			info.Addrs = append(info.Addrs, addr.String())
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, RoutingInfo{Gateway: defaultGateway(), DNS: resolvers()}
}

// defaultGateway reads the IPv4 default route out of /proc/net/route.
func defaultGateway() string {
	file, err := os.Open("/proc/net/route")
	if err != nil {
		return ""
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	first := true
	for scanner.Scan() {
		if first {
			first = false
			continue
		}
		fields := strings.Fields(scanner.Text())
		if len(fields) < 4 {
			continue
		}
		if fields[1] != "00000000" {
			continue
		}
		raw, err := strconv.ParseUint(fields[2], 16, 32)
		if err != nil {
			continue
		}
		// The kernel prints the address little-endian in hex.
		return fmt.Sprintf("%d.%d.%d.%d", byte(raw), byte(raw>>8), byte(raw>>16), byte(raw>>24))
	}
	return ""
}

func resolvers() []string {
	var out []string
	for _, line := range strings.Split(readFileString("/etc/resolv.conf"), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "nameserver" {
			out = append(out, fields[1])
		}
	}
	return out
}

func collectLimits() LimitsInfo {
	info := LimitsInfo{
		FileMax:    parseIntFile("/proc/sys/fs/file-max"),
		Somaxconn:  parseIntFile("/proc/sys/net/core/somaxconn"),
		Overcommit: parseIntFile("/proc/sys/vm/overcommit_memory"),
	}
	var lim syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &lim); err == nil {
		info.Nofile = RlimitInfo{Soft: int64(lim.Cur), Hard: int64(lim.Max)}
	}
	if value := readTrimmed("/sys/fs/selinux/enforce"); value != "" {
		if value == "1" {
			info.SELinux = "enforcing"
		} else {
			info.SELinux = "permissive"
		}
	} else if !pathExists("/sys/fs/selinux") {
		info.SELinux = "disabled"
	}
	if value := readTrimmed("/sys/module/apparmor/parameters/enabled"); value != "" {
		if strings.EqualFold(value, "Y") {
			info.AppArmor = "enabled"
		} else {
			info.AppArmor = "disabled"
		}
	}
	return info
}

func parseIntFile(path string) int64 {
	value, err := strconv.ParseInt(readTrimmed(path), 10, 64)
	if err != nil {
		return 0
	}
	return value
}

func collectCgroupLimits() CgroupInfo {
	info := CgroupInfo{Version: 1}
	root := "/sys/fs/cgroup"
	if pathExists(filepath.Join(root, "cgroup.controllers")) {
		info.Version = 2
		info.MemoryMax = parseCgroupInt(filepath.Join(root, "memory.max"))
		info.CPUMax = readTrimmed(filepath.Join(root, "cpu.max"))
		info.PidsMax = parseCgroupInt(filepath.Join(root, "pids.max"))
		info.PidsCurrent = parseCgroupInt(filepath.Join(root, "pids.current"))
		return info
	}
	// v1: the container's own subtree is named by /proc/self/cgroup.
	sub := firstCgroupPath("/proc/self/cgroup")
	if sub == "" {
		return info
	}
	for _, controller := range []string{"memory", "cpu", "pids"} {
		base := filepath.Join(root, controller, sub)
		switch controller {
		case "memory":
			info.MemoryMax = parseCgroupInt(filepath.Join(base, "memory.limit_in_bytes"))
		case "cpu":
			quota := parseIntFile(filepath.Join(base, "cpu.cfs_quota_us"))
			period := parseIntFile(filepath.Join(base, "cpu.cfs_period_us"))
			if quota > 0 && period > 0 {
				info.CPUMax = fmt.Sprintf("%d %d", quota, period)
			} else {
				info.CPUMax = "max"
			}
		case "pids":
			info.PidsMax = parseCgroupInt(filepath.Join(base, "pids.max"))
			info.PidsCurrent = parseIntFile(filepath.Join(base, "pids.current"))
		}
	}
	return info
}

// parseCgroupInt reads a cgroup value where "max" means no limit.
func parseCgroupInt(path string) int64 {
	raw := readTrimmed(path)
	if raw == "" || raw == "max" {
		return 0
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value < 0 {
		return 0
	}
	return value
}

func firstCgroupPath(path string) string {
	for _, line := range strings.Split(readFileString(path), "\n") {
		parts := strings.SplitN(strings.TrimSpace(line), ":", 3)
		if len(parts) == 3 && parts[2] != "" && parts[2] != "/" {
			return parts[2]
		}
	}
	return ""
}

func collectWork() WorkInfo {
	info := WorkInfo{}
	if entries, err := os.ReadDir("/work/repos"); err == nil {
		info.Repos = len(entries)
	}
	if entries, err := os.ReadDir("/work/users"); err == nil {
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			user := WorkUser{Name: entry.Name()}
			if size, ok := dirSize(filepath.Join("/work/users", entry.Name())); ok {
				user.HomeBytes = size
			}
			info.Users = append(info.Users, user)
		}
	}
	return info
}

// dirSize is a statfs of the directory itself: walking a checkout would cost
// seconds and tell us nothing a statfs does not.
func dirSize(path string) (int64, bool) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return 0, false
	}
	return int64(stat.Blocks-stat.Bavail) * int64(stat.Bsize), true
}

func collectTime() TimeInfo {
	info := TimeInfo{Now: time.Now().Format(time.RFC3339), Load: map[string]float64{}}
	if fields := strings.Fields(readTrimmed("/proc/uptime")); len(fields) > 0 {
		if secs, err := strconv.ParseFloat(fields[0], 64); err == nil {
			info.UptimeS = int64(secs)
		}
	}
	load1, load5, load15, running, blocked, ok := parseLoadavg(readTrimmed("/proc/loadavg"))
	if ok {
		info.Load["1"], info.Load["5"], info.Load["15"] = load1, load5, load15
		info.Load["running"] = float64(running)
		info.Load["blocked"] = float64(blocked)
	}
	return info
}

// parseLoadavg reads /proc/loadavg, whose last two fields are runnable and
// blocked process counts.
func parseLoadavg(s string) (load1, load5, load15 float64, running, blocked int, ok bool) {
	fields := strings.Fields(s)
	if len(fields) < 5 {
		return 0, 0, 0, 0, 0, false
	}
	load1, _ = strconv.ParseFloat(fields[0], 64)
	load5, _ = strconv.ParseFloat(fields[1], 64)
	load15, _ = strconv.ParseFloat(fields[2], 64)
	counts := strings.SplitN(fields[3], "/", 2)
	if len(counts) == 2 {
		running, _ = strconv.Atoi(counts[0])
		total, _ := strconv.Atoi(counts[1])
		blocked = total - running
		if blocked < 0 {
			blocked = 0
		}
	}
	return load1, load5, load15, running, blocked, true
}

// unameFields asks uname(1) rather than syscall.Uname, whose field layout
// differs per platform for no benefit here.
func unameFields() (release, arch string) {
	out, err := exec.Command("uname", "-r", "-m").Output()
	if err != nil {
		return "", ""
	}
	fields := strings.Fields(string(out))
	if len(fields) >= 2 {
		return fields[0], fields[1]
	}
	if len(fields) == 1 {
		return fields[0], ""
	}
	return "", ""
}

func bootTime() string {
	uptime := readTrimmed("/proc/uptime")
	fields := strings.Fields(uptime)
	if len(fields) == 0 {
		return ""
	}
	secs, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return ""
	}
	return time.Now().Add(-time.Duration(secs) * time.Second).Format(time.RFC3339)
}

func round1(v float64) float64 {
	return float64(int(v*10+0.5)) / 10
}
