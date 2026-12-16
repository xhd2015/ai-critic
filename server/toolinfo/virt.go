package toolinfo

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// virtSignatures maps the DMI strings hypervisors write to a short name.
var virtSignatures = []struct {
	name  string
	match []string
}{
	{"kvm", []string{"kvm", "alibaba cloud", "amazon ec2", "google compute engine", "openstack", "red hat", "qemu"}},
	{"vmware", []string{"vmware"}},
	{"vbox", []string{"virtualbox", "innotek"}},
	{"hyperv", []string{"hyper-v", "microsoft corporation virtual machine"}},
	{"xen", []string{"xen"}},
}

// collectVirt decides whether this is a virtual machine and whether it is a
// container, and records the evidence: a conclusion without evidence is not
// something a person should have to trust.
func collectVirt(notes []string) (OSInfoVirt, []string) {
	virt := OSInfoVirt{VM: "none", Container: "none"}

	vendor, product, _, ok := smbiosSystem()
	if ok {
		haystack := strings.ToLower(vendor + " " + product)
		for _, sig := range virtSignatures {
			matched := false
			for _, needle := range sig.match {
				if strings.Contains(haystack, needle) {
					matched = true
					break
				}
			}
			if matched {
				virt.VM = sig.name
				virt.VMVendor = strings.TrimSpace(vendor + " " + product)
				virt.Evidence = append(virt.Evidence, "dmi="+virt.VMVendor)
				break
			}
		}
	} else {
		notes = append(notes, "/sys/firmware/dmi/tables/DMI not readable: vm detection fell back to cpu flags")
	}
	if virt.VM == "none" && strings.Contains(readFileString("/proc/cpuinfo"), "hypervisor") {
		virt.VM = "unknown"
		virt.Evidence = append(virt.Evidence, "cpuinfo.hypervisor")
	}

	switch {
	case pathExists("/.dockerenv"):
		virt.Container = "docker"
		virt.Evidence = append(virt.Evidence, "/.dockerenv")
	case pathExists("/run/.containerenv"):
		virt.Container = "podman"
		virt.Evidence = append(virt.Evidence, "/run/.containerenv")
	}
	cgroupData := readFileString("/proc/self/cgroup")
	for _, marker := range []struct{ needle, name string }{
		{"docker", "docker"}, {"kubepods", "containerd"}, {"containerd", "containerd"},
		{"libpod", "podman"}, {"lxc", "lxc"},
	} {
		if strings.Contains(cgroupData, marker.needle) {
			if virt.Container == "none" {
				virt.Container = marker.name
			}
			virt.Evidence = append(virt.Evidence, "cgroup="+marker.needle)
			break
		}
	}
	if virt.Container == "none" && mountHasOverlay("/proc/self/mountinfo") {
		virt.Container = "unknown"
		virt.Evidence = append(virt.Evidence, "rootfs=overlay")
	}
	// A memory limit below the machine's own total is a container limit: on a
	// pod this is often the only marker left (cgroup v2 shows "0::/").
	if limit := parseCgroupInt("/sys/fs/cgroup/memory.max"); limit > 0 {
		total := parseMemInfo(readFileString("/proc/meminfo"))["MemTotal"]
		if total > 0 && limit < total {
			virt.Evidence = append(virt.Evidence,
				fmt.Sprintf("cgroup.memory.max %s < MemTotal %s", humanBytes(limit), humanBytes(total)))
			if virt.Container == "none" {
				virt.Container = "unknown"
			}
		}
	}
	if pathExists("/var/run/secrets/kubernetes.io/serviceaccount") || strings.Contains(cgroupData, "kubepods") {
		virt.Orchestrator = "kubernetes"
	}
	if len(virt.Evidence) == 0 {
		virt.Evidence = append(virt.Evidence, "no virtualisation markers found")
	}
	return virt, notes
}

// mountHasOverlay reports whether any mount uses the overlay filesystem, which
// is how a container's rootfs shows up.
func mountHasOverlay(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 9 && strings.Contains(fields[len(fields)-3], "overlay") {
			return true
		}
		if len(fields) >= 3 && fields[2] == "overlay" {
			return true
		}
	}
	return false
}

// procUptimeSeconds is shared by the uptime renderings.
func procUptimeSeconds() int64 {
	fields := strings.Fields(readTrimmed("/proc/uptime"))
	if len(fields) == 0 {
		return 0
	}
	var secs int64
	for i := 0; i < len(fields[0]); i++ {
		c := fields[0][i]
		if c < '0' || c > '9' {
			break
		}
		secs = secs*10 + int64(c-'0')
	}
	return secs
}

// hostnameFileFallback keeps hostname honest on images where unshare gave the
// process a different name than the file says.
func hostnameFileFallback() string {
	value := readTrimmed("/etc/hostname")
	if value == "" {
		return filepath.Base("/")
	}
	return value
}
