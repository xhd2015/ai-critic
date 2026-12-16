package toolinfo

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// liveResult is everything one sampling window produces.
type liveResult struct {
	CPU    *CPUUsage
	Memory *MemoryUsage
	IO     IOInfo
	Time   TimeInfo
}

// samplePoint is the raw counters at one instant.
type samplePoint struct {
	at       time.Time
	stat     map[string]cpuTimes
	disk     map[string]diskCounters
	cgroup   cgroupCounters
	vm       map[string]int64
	mem      map[string]int64
	pressure map[string]*Pressure
}

// cpuTimes is one /proc/stat cpu line.
type cpuTimes struct {
	user, nice, system, idle, iowait, irq, softirq, steal int64
}

func (c cpuTimes) total() int64 {
	return c.user + c.nice + c.system + c.idle + c.iowait + c.irq + c.softirq + c.steal
}

func (c cpuTimes) minus(o cpuTimes) cpuTimes {
	return cpuTimes{
		user: c.user - o.user, nice: c.nice - o.nice, system: c.system - o.system,
		idle: c.idle - o.idle, iowait: c.iowait - o.iowait, irq: c.irq - o.irq,
		softirq: c.softirq - o.softirq, steal: c.steal - o.steal,
	}
}

// diskCounters are the /proc/diskstats fields we use.
type diskCounters struct {
	reads, sectorsRead, msReading   int64
	writes, sectorsWritten, msWrite int64
	msIO                            int64
}

// cgroupCounters are the container's monotonic counters.
type cgroupCounters struct {
	cpuUsageUS int64
	readBytes  int64
	writeBytes int64
	ios        int64
}

// sampleLive measures one window (or the average of several) of processor,
// memory and io activity.
func sampleLive(ctx context.Context, interval time.Duration, samples int) (liveResult, error) {
	if samples < 1 {
		samples = 1
	}
	first, err := takeSamplePoint()
	if err != nil {
		return liveResult{}, err
	}
	for i := 0; i < samples; i++ {
		select {
		case <-ctx.Done():
			return liveResult{}, ctx.Err()
		case <-time.After(interval):
		}
	}
	second, err := takeSamplePoint()
	if err != nil {
		return liveResult{}, err
	}
	elapsed := second.at.Sub(first.at)
	if elapsed <= 0 {
		elapsed = interval
	}
	elapsedS := elapsed.Seconds()

	result := liveResult{
		CPU:    cpuUsageFrom(first, second, elapsedS),
		Memory: memoryUsageFrom(second),
		IO:     ioFrom(first, second, elapsedS),
		Time:   collectTime(),
	}
	return result, nil
}

// takeSamplePoint reads every counter the live sections need.
func takeSamplePoint() (samplePoint, error) {
	point := samplePoint{at: time.Now()}
	point.stat = parseProcStat(readFileString("/proc/stat"))
	if len(point.stat) == 0 {
		return point, fmt.Errorf("/proc/stat is not readable")
	}
	point.disk = parseDiskstats(readFileString("/proc/diskstats"))
	point.cgroup = readCgroupCounters()
	point.vm = parseVMStat(readFileString("/proc/vmstat"))
	point.mem = parseMemInfo(readFileString("/proc/meminfo"))
	point.pressure = readPressures()
	return point, nil
}

// parseProcStat reads the aggregate and per-cpu lines of /proc/stat.
func parseProcStat(data string) map[string]cpuTimes {
	out := map[string]cpuTimes{}
	for _, line := range strings.Split(data, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 || !strings.HasPrefix(fields[0], "cpu") {
			continue
		}
		values := make([]int64, 8)
		for i := 1; i < len(fields) && i <= 8; i++ {
			values[i-1], _ = strconv.ParseInt(fields[i], 10, 64)
		}
		out[fields[0]] = cpuTimes{
			user: values[0], nice: values[1], system: values[2], idle: values[3],
			iowait: values[4], irq: values[5], softirq: values[6], steal: values[7],
		}
	}
	return out
}

// procCounts reads the runnable and blocked process counts /proc/stat reports.
func procCounts(data string) (running, blocked int) {
	for _, line := range strings.Split(data, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		switch fields[0] {
		case "procs_running":
			running, _ = strconv.Atoi(fields[1])
		case "procs_blocked":
			blocked, _ = strconv.Atoi(fields[1])
		}
	}
	return running, blocked
}

// parseDiskstats reads the per-device counters.
func parseDiskstats(data string) map[string]diskCounters {
	out := map[string]diskCounters{}
	for _, line := range strings.Split(data, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 14 {
			continue
		}
		name := fields[2]
		value := func(i int) int64 {
			v, _ := strconv.ParseInt(fields[i], 10, 64)
			return v
		}
		out[name] = diskCounters{
			reads: value(3), sectorsRead: value(5), msReading: value(6),
			writes: value(7), sectorsWritten: value(9), msWrite: value(10),
			msIO: value(12),
		}
	}
	return out
}

// parseVMStat reads /proc/vmstat's monotonic counters.
func parseVMStat(data string) map[string]int64 {
	out := map[string]int64{}
	for _, line := range strings.Split(data, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		if value, err := strconv.ParseInt(fields[1], 10, 64); err == nil {
			out[fields[0]] = value
		}
	}
	return out
}

// readPressures reads PSI for the three resources, when the kernel has it.
func readPressures() map[string]*Pressure {
	out := map[string]*Pressure{}
	for _, resource := range []string{"io", "cpu", "memory"} {
		data := readFileString(filepath.Join("/proc/pressure", resource))
		if data == "" {
			continue
		}
		if p := parsePressure(data); p != nil {
			out[resource] = p
		}
	}
	return out
}

// parsePressure reads one PSI file: lines of "some avg10=… avg60=… avg300=… total=…"
// and, when the kernel reports it, the "full" line.
func parsePressure(data string) *Pressure {
	result := &Pressure{}
	found := false
	for _, line := range strings.Split(data, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		values := map[string]float64{}
		for _, pair := range fields[1:] {
			key, value, ok := strings.Cut(pair, "=")
			if !ok {
				continue
			}
			parsed, err := strconv.ParseFloat(value, 64)
			if err != nil {
				continue
			}
			values[key] = parsed
		}
		entry := PressureLine{
			Avg10: values["avg10"], Avg60: values["avg60"], Avg300: values["avg300"],
			TotalUS: int64(values["total"]),
		}
		switch fields[0] {
		case "some":
			result.Some = entry
			found = true
		case "full":
			full := entry
			result.Full = &full
		}
	}
	if !found {
		return nil
	}
	return result
}

// readCgroupCounters reads the container's monotonic cpu and io counters.
func readCgroupCounters() cgroupCounters {
	root := "/sys/fs/cgroup"
	out := cgroupCounters{}
	if pathExists(filepath.Join(root, "cgroup.controllers")) {
		for _, line := range strings.Split(readFileString(filepath.Join(root, "cpu.stat")), "\n") {
			fields := strings.Fields(line)
			if len(fields) == 2 && fields[0] == "usage_usec" {
				out.cpuUsageUS, _ = strconv.ParseInt(fields[1], 10, 64)
			}
		}
		for _, line := range strings.Split(readFileString(filepath.Join(root, "io.stat")), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue // blank line, or a device with no counters yet
			}
			for _, pair := range fields[1:] {
				key, value, ok := strings.Cut(pair, "=")
				if !ok {
					continue
				}
				parsed, _ := strconv.ParseInt(value, 10, 64)
				switch key {
				case "rbytes":
					out.readBytes += parsed
				case "wbytes":
					out.writeBytes += parsed
				case "rios", "wios":
					out.ios += parsed
				}
			}
		}
		return out
	}
	sub := firstCgroupPath("/proc/self/cgroup")
	if sub == "" {
		return out
	}
	out.cpuUsageUS = parseIntFile(filepath.Join(root, "cpuacct", sub, "cpuacct.usage")) / 1000
	out.readBytes = parseIntFile(filepath.Join(root, "blkio", sub, "blkio.throttle.io_service_bytes_recursive"))
	return out
}

// cpuUsageFrom turns two /proc/stat snapshots into percentages.
func cpuUsageFrom(first, second samplePoint, elapsedS float64) *CPUUsage {
	usage := &CPUUsage{IntervalMS: int(elapsedS * 1000), Breakdown: map[string]float64{}, Load: map[string]float64{}}
	before, after := first.stat["cpu"], second.stat["cpu"]
	delta := after.minus(before)
	total := delta.total()
	if total > 0 {
		pct := func(v int64) float64 { return round1(float64(v) / float64(total) * 100) }
		usage.Breakdown["user"] = pct(delta.user - delta.nice)
		usage.Breakdown["nice"] = pct(delta.nice)
		usage.Breakdown["system"] = pct(delta.system)
		usage.Breakdown["iowait"] = pct(delta.iowait)
		usage.Breakdown["irq"] = pct(delta.irq)
		usage.Breakdown["softirq"] = pct(delta.softirq)
		usage.Breakdown["steal"] = pct(delta.steal)
		usage.Breakdown["idle"] = pct(delta.idle)
		usage.TotalPct = round1(100 - usage.Breakdown["idle"])
	}

	// Per core: sorted by index so the report's "hottest core" is stable.
	var cores []string
	for name := range second.stat {
		if name != "cpu" {
			cores = append(cores, name)
		}
	}
	sort.Slice(cores, func(i, j int) bool { return coreIndex(cores[i]) < coreIndex(cores[j]) })
	for _, name := range cores {
		deltaCore := second.stat[name].minus(first.stat[name])
		if total := deltaCore.total(); total > 0 {
			usage.PerCorePct = append(usage.PerCorePct, round1(float64(total-deltaCore.idle)/float64(total)*100))
		}
	}

	if load1, load5, load15, _, _, ok := parseLoadavg(readTrimmed("/proc/loadavg")); ok {
		usage.Load["1"], usage.Load["5"], usage.Load["15"] = load1, load5, load15
	}
	// /proc/stat names the counts; loadavg's fourth field is running/total, whose
	// difference is "not running", not "blocked".
	usage.Running, usage.Blocked = procCounts(readFileString("/proc/stat"))

	cg := cgroupCPUUsage(first, second, elapsedS)
	usage.Cgroup = cg
	return usage
}

func coreIndex(name string) int {
	value, err := strconv.Atoi(strings.TrimPrefix(name, "cpu"))
	if err != nil {
		return 1 << 20
	}
	return value
}

// cgroupCPUUsage is the container's CPU budget and consumption: a pod's
// processes can look idle on the host and still be throttled.
func cgroupCPUUsage(first, second samplePoint, elapsedS float64) *CgroupCPUUsage {
	if second.cgroup.cpuUsageUS == 0 {
		return nil
	}
	usage := &CgroupCPUUsage{
		UsageCores: round1(float64(second.cgroup.cpuUsageUS-first.cgroup.cpuUsageUS) / 1e6 / elapsedS),
	}
	if quota, period, ok := parseCPUMax(readTrimmed("/sys/fs/cgroup/cpu.max")); ok && period > 0 {
		usage.QuotaCores = round1(float64(quota) / float64(period))
		if usage.QuotaCores > 0 {
			usage.PctOfQuota = round1(usage.UsageCores / usage.QuotaCores * 100)
		}
	}
	for _, line := range strings.Split(readFileString("/sys/fs/cgroup/cpu.stat"), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		value, _ := strconv.ParseInt(fields[1], 10, 64)
		switch fields[0] {
		case "nr_throttled":
			usage.NrThrottled = value
		case "throttled_usec":
			usage.ThrottledUS = value
		}
	}
	return usage
}

// parseCPUMax reads cgroup v2's "quota period" pair, where "max" means no limit.
func parseCPUMax(raw string) (quota, period int64, ok bool) {
	fields := strings.Fields(raw)
	if len(fields) != 2 || fields[0] == "max" {
		return 0, 0, false
	}
	q, err1 := strconv.ParseInt(fields[0], 10, 64)
	p, err2 := strconv.ParseInt(fields[1], 10, 64)
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return q, p, true
}

// memoryUsageFrom is the live side of memory: container usage and reclaim.
func memoryUsageFrom(point samplePoint) *MemoryUsage {
	usage := &MemoryUsage{}
	if current := parseCgroupInt("/sys/fs/cgroup/memory.current"); current > 0 {
		cg := &CgroupMemoryUsage{CurrentBytes: current, MaxBytes: parseCgroupInt("/sys/fs/cgroup/memory.max")}
		if cg.MaxBytes > 0 {
			cg.UsedPct = round1(float64(cg.CurrentBytes) / float64(cg.MaxBytes) * 100)
		}
		for _, line := range strings.Split(readFileString("/sys/fs/cgroup/memory.stat"), "\n") {
			fields := strings.Fields(line)
			if len(fields) != 2 {
				continue
			}
			value, _ := strconv.ParseInt(fields[1], 10, 64)
			switch fields[0] {
			case "anon":
				cg.AnonBytes = value
			case "file":
				cg.FileBytes = value
			case "inactive_file":
				cg.InactiveFile = value
			}
		}
		usage.Cgroup = cg
	}
	return usage
}

// ioFrom turns two snapshots into pressure, throughput and fault rates.
func ioFrom(first, second samplePoint, elapsedS float64) IOInfo {
	return ioFromMounts(first, second, elapsedS, deviceMounts())
}

// ioFromMounts is ioFrom with the mount table injected, so a test can describe
// the devices instead of depending on the machine it runs on.
func ioFromMounts(first, second samplePoint, elapsedS float64, mountsByDevice map[string][]string) IOInfo {
	info := IOInfo{Pressure: PressureSet{
		IO: second.pressure["io"], CPU: second.pressure["cpu"], Memory: second.pressure["memory"],
	}}
	info.Faults = FaultInfo{
		MajfltPerS:       perSecond(second.vm["pgmajfault"]-first.vm["pgmajfault"], elapsedS),
		PgscanDirectPerS: perSecond(second.vm["pgscan_direct"]-first.vm["pgscan_direct"], elapsedS),
	}
	var names []string
	for name := range second.disk {
		if _, ok := mountsByDevice[name]; ok {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		before, after := first.disk[name], second.disk[name]
		reads, writes := after.reads-before.reads, after.writes-before.writes
		device := DeviceIO{
			Name:      name,
			Mounts:    mountsByDevice[name],
			Model:     readTrimmed(filepath.Join("/sys/block", name, "device/model")),
			ReadIOPS:  perSecond(reads, elapsedS),
			WriteIOPS: perSecond(writes, elapsedS),
			ReadMBps:  round1(float64(after.sectorsRead-before.sectorsRead) * 512 / 1e6 / elapsedS),
			WriteMBps: round1(float64(after.sectorsWritten-before.sectorsWritten) * 512 / 1e6 / elapsedS),
		}
		if total := reads + writes; total > 0 {
			device.AwaitMS = round1(float64(after.msReading-before.msReading+after.msWrite-before.msWrite) / float64(total))
		}
		device.UtilPct = round1(float64(after.msIO-before.msIO) / (elapsedS * 1000) * 100)
		if rot := readTrimmed(filepath.Join("/sys/block", name, "queue/rotational")); rot == "0" || rot == "1" {
			ssd := rot == "0"
			device.Rotational = &ssd
		}
		info.Devices = append(info.Devices, device)
	}
	if second.cgroup.readBytes > 0 || second.cgroup.writeBytes > 0 || second.cgroup.ios > 0 {
		info.Cgroup = &CgroupIOUsage{
			ReadBytes:  second.cgroup.readBytes - first.cgroup.readBytes,
			WriteBytes: second.cgroup.writeBytes - first.cgroup.writeBytes,
			IOs:        second.cgroup.ios - first.cgroup.ios,
			Pressure:   second.pressure["io"],
		}
	}
	return info
}

func perSecond(delta int64, elapsedS float64) float64 {
	if elapsedS <= 0 || delta < 0 {
		return 0
	}
	return round1(float64(delta) / elapsedS)
}

// deviceMounts maps a block device name to the mounts backed by it.
func deviceMounts() map[string][]string {
	out := map[string][]string{}
	for mount, pair := range parseMounts(readFileString("/proc/mounts")) {
		if device := blockDeviceOf(pair[0]); device != "" {
			out[device] = append(out[device], mount)
		}
	}
	for name := range out {
		sort.Strings(out[name])
	}
	return out
}

// --- rendering --------------------------------------------------------------

func cpuUsageLine(usage *CPUUsage) string {
	if usage == nil {
		return "unavailable"
	}
	return fmt.Sprintf("%.1f%% (user %.1f · system %.1f · iowait %.1f · steal %.1f · idle %.1f)",
		usage.TotalPct, usage.Breakdown["user"], usage.Breakdown["system"],
		usage.Breakdown["iowait"], usage.Breakdown["steal"], usage.Breakdown["idle"])
}

func cpuUsageDetails(usage *CPUUsage, now TimeInfo) []string {
	if usage == nil {
		return nil
	}
	var lines []string
	lines = append(lines, fmt.Sprintf("load %.2f / %.2f / %.2f   running %d  blocked %d   %s",
		usage.Load["1"], usage.Load["5"], usage.Load["15"], usage.Running, usage.Blocked, hottestCore(usage)))
	if cg := usage.Cgroup; cg != nil {
		line := fmt.Sprintf("cgroup %.1f cores", cg.UsageCores)
		if cg.QuotaCores > 0 {
			line += fmt.Sprintf(" of %.0f (%.1f%% of quota)", cg.QuotaCores, cg.PctOfQuota)
		} else {
			line += " (no quota)"
		}
		if cg.NrThrottled > 0 {
			line += fmt.Sprintf(" · throttled %d× (%s)", cg.NrThrottled, durationText(time.Duration(cg.ThrottledUS)*time.Microsecond))
		}
		lines = append(lines, line)
	}
	return lines
}

func hottestCore(usage *CPUUsage) string {
	if len(usage.PerCorePct) == 0 {
		return "no per-core data"
	}
	best, bestPct := 0, usage.PerCorePct[0]
	for i, pct := range usage.PerCorePct {
		if pct > bestPct {
			best, bestPct = i, pct
		}
	}
	return fmt.Sprintf("hottest core cpu%d %.0f%%", best, bestPct)
}

func memUsageLine(mem MemoryInfo) string {
	return fmt.Sprintf("%s / %s (%.1f%%)  available %s  swap %s",
		humanBytes(mem.UsedBytes), humanBytes(mem.TotalBytes), mem.UsedPct,
		humanBytes(mem.AvailableBytes), humanBytes(mem.SwapTotalBytes))
}

func memUsageDetails(mem MemoryInfo, cg CgroupInfo) []string {
	var lines []string
	lines = append(lines, fmt.Sprintf("cached %s · buffers %s · slab %s",
		humanBytes(mem.Breakdown["cached"]), humanBytes(mem.Breakdown["buffers"]), humanBytes(mem.Breakdown["slab"])))
	if usage := mem.Usage; usage != nil && usage.Cgroup != nil {
		c := usage.Cgroup
		line := fmt.Sprintf("cgroup %s / %s (%.1f%%)",
			humanBytes(c.CurrentBytes), cgroupLimitText(c.MaxBytes), c.UsedPct)
		// Page cache counts toward a container's usage but is reclaimable: on the
		// pod, 13 GiB of 16 GiB is page cache left by gitp2p worktrees. Naming the
		// split keeps "80% used" from reading like memory pressure.
		if c.AnonBytes > 0 || c.FileBytes > 0 {
			line += fmt.Sprintf(" · anon %s · file %s (reclaimable)",
				humanBytes(c.AnonBytes), humanBytes(c.FileBytes))
		}
		if usage.Reclaim.PgscanPerS > 0 {
			line += fmt.Sprintf(" · reclaim %.0f pg/s", usage.Reclaim.PgscanPerS)
		}
		lines = append(lines, line)
	} else if cg.MemoryMax > 0 {
		lines = append(lines, "cgroup limit "+humanBytes(cg.MemoryMax))
	}
	return lines
}

func ioLines(info IOInfo) []string {
	var lines []string
	if p := info.Pressure.IO; p != nil {
		line := fmt.Sprintf("pressure some %.2f / %.2f / %.2f", p.Some.Avg10, p.Some.Avg60, p.Some.Avg300)
		if p.Full != nil {
			line += fmt.Sprintf("   full %.2f / %.2f / %.2f", p.Full.Avg10, p.Full.Avg60, p.Full.Avg300)
		}
		lines = append(lines, line+"  (avg10/60/300)")
	} else {
		lines = append(lines, "pressure unavailable (PSI needs kernel >= 4.20); showing iowait + diskstats")
	}
	for _, d := range info.Devices {
		line := fmt.Sprintf("%s (%s)  %.0f io/s  %.1f MB/s read  %.1f MB/s write  await %.1fms  util %.0f%%",
			d.Name, firstNonEmpty(strings.Join(d.Mounts, ","), "-"), d.ReadIOPS+d.WriteIOPS,
			d.ReadMBps, d.WriteMBps, d.AwaitMS, d.UtilPct)
		lines = append(lines, line)
	}
	if cg := info.Cgroup; cg != nil && (cg.ReadBytes > 0 || cg.WriteBytes > 0 || cg.IOs > 0) {
		lines = append(lines, fmt.Sprintf("cgroup %s read  %s write  %d io",
			humanBytes(cg.ReadBytes), humanBytes(cg.WriteBytes), cg.IOs))
	}
	if info.Faults.MajfltPerS > 0 || info.Faults.PgscanDirectPerS > 0 {
		lines = append(lines, fmt.Sprintf("majflt %.1f/s   direct-scan %.0f pg/s",
			info.Faults.MajfltPerS, info.Faults.PgscanDirectPerS))
	}
	return lines
}

// statExists reports whether a /proc or /sys path is present: used by tests that
// pin a fixture directory.
func statExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
