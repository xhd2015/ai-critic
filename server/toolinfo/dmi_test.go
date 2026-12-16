package toolinfo

import (
	"encoding/binary"
	"testing"
)

// buildSMBIOS assembles a structure table the way the kernel exposes it: header,
// formatted area, NUL-terminated strings, closing NUL.
func buildSMBIOS(structs ...smbiosStructFixture) []byte {
	var out []byte
	for _, s := range structs {
		length := len(s.fields) + 4
		out = append(out, s.typ, byte(length), 0, 0)
		out = append(out, s.fields...)
		for _, str := range s.strings {
			out = append(out, str...)
			out = append(out, 0)
		}
		out = append(out, 0)
	}
	return out
}

type smbiosStructFixture struct {
	typ     byte
	fields  []byte
	strings []string
}

// memoryDevice builds a type 17 structure. sizeMiB == 0xFFFF means "unknown",
// 0 means the slot is empty.
func memoryDevice(sizeMiB uint16, manufacturer, partNumber string, speedMHz uint16, memType byte) smbiosStructFixture {
	fields := make([]byte, 0x28)
	binary.LittleEndian.PutUint16(fields[0x0C:], sizeMiB)
	fields[0x0E] = 0x09 // DIMM
	fields[0x0F] = 1    // Device Locator string
	fields[0x11] = memType
	binary.LittleEndian.PutUint16(fields[0x14:], speedMHz)
	fields[0x16] = 2 // Manufacturer
	fields[0x19] = 4 // Part Number (after Device Locator, Manufacturer, Serial)
	return smbiosStructFixture{typ: 17, fields: fields, strings: []string{"DIMM_A1", manufacturer, "SN123", partNumber}}
}

// systemInfo builds a type 1 structure: the hypervisor's own description of the
// machine it pretends to be.
func systemInfo(manufacturer, product string) smbiosStructFixture {
	fields := make([]byte, 0x1B)
	fields[0] = 1 // Manufacturer
	fields[1] = 2 // Product Name
	fields[2] = 3 // Version
	return smbiosStructFixture{typ: 1, fields: fields, strings: []string{manufacturer, product, "1.0"}}
}

// TestSMBIOSModules: the DIMMs are the part of the memory story only SMBIOS can
// tell (part number, speed, type).
func TestSMBIOSModules(t *testing.T) {
	table := parseSMBIOS(buildSMBIOS(
		systemInfo("Alibaba Cloud", "ecs.g7.large"),
		// 16 GiB: the plain Size field tops out at 32767 MiB, so bigger modules
		// use the extended field instead.
		memoryDevice(16384, "Samsung", "M393A4K40DB3-CWE", 3200, 0x1A),
		memoryDevice(16384, "Samsung", "M393A4K40DB3-CWE", 3200, 0x1A),
		memoryDevice(0, "", "", 0, 0),               // empty slot: skipped
		memoryDevice(0xFFFF, "SK Hynix", "X", 0, 0), // unknown size: skipped
	))
	if len(table) != 5 {
		t.Fatalf("parsed %d structures, want 5", len(table))
	}
	modules, note := modulesFromTable(table)
	if note != "" {
		t.Fatalf("note = %q", note)
	}
	if len(modules) != 2 {
		t.Fatalf("modules = %+v, want the two populated slots", modules)
	}
	first := modules[0]
	if first.Manufacturer != "Samsung" || first.PartNumber != "M393A4K40DB3-CWE" {
		t.Fatalf("module = %+v", first)
	}
	if first.SizeBytes != 16384*1024*1024 {
		t.Fatalf("size = %d", first.SizeBytes)
	}
	if first.SpeedMHz != 3200 || first.Type != "DDR4" {
		t.Fatalf("speed/type = %d/%q", first.SpeedMHz, first.Type)
	}
}

// TestSMBIOSExtendedSize: a 64 GiB module reports 0x7FFF in the plain Size field
// and its real size in MiB at offset 0x1C.
func TestSMBIOSExtendedSize(t *testing.T) {
	module := memoryDevice(0x7FFF, "Micron", "MTA36ASF8G72PZ", 2933, 0x1A)
	binary.LittleEndian.PutUint32(module.fields[0x1C:], 65536) // 64 GiB in MiB
	modules, note := modulesFromTable(parseSMBIOS(buildSMBIOS(module)))
	if note != "" || len(modules) != 1 {
		t.Fatalf("modules = %+v, note = %q", modules, note)
	}
	if modules[0].SizeBytes != 65536*1024*1024 {
		t.Fatalf("size = %d", modules[0].SizeBytes)
	}
}

// TestSMBIOSModulesWithoutATable: a container has no DMI, and saying why is the
// honest answer.
func TestSMBIOSModulesWithoutATable(t *testing.T) {
	modules, note := modulesFromTable(parseSMBIOS([]byte{0x11, 0x03}))
	if len(modules) != 0 || note == "" {
		t.Fatalf("modules = %+v, note = %q", modules, note)
	}
}

// TestSMBIOSStringIndexing: SMBIOS strings are 1-based and out-of-range indexes
// must not panic.
func TestSMBIOSStringIndexing(t *testing.T) {
	table := parseSMBIOS(buildSMBIOS(systemInfo("KVM", "Standard PC (i440FX)")))
	if len(table) != 1 {
		t.Fatalf("table = %+v", table)
	}
	if got := table[0].String(1); got != "KVM" {
		t.Fatalf("String(1) = %q", got)
	}
	if got := table[0].String(9); got != "" {
		t.Fatalf("out-of-range String(9) = %q", got)
	}
	if got := table[0].String(0); got != "" {
		t.Fatalf("String(0) = %q, want empty", got)
	}
}

// TestSMBIOSSystemIsReadableByVirt: the virt section asks the same table who the
// hypervisor claims to be.
func TestSMBIOSSystemIsReadableByVirt(t *testing.T) {
	table := parseSMBIOS(buildSMBIOS(systemInfo("VMware, Inc.", "VMware Virtual Platform")))
	if len(table) != 1 || table[0].Type != 1 {
		t.Fatalf("table = %+v", table)
	}
	if vendor, product := table[0].String(1), table[0].String(2); vendor != "VMware, Inc." || product != "VMware Virtual Platform" {
		t.Fatalf("system = %q / %q", vendor, product)
	}
}

// TestGlibcParsers: two sources, both cheap, neither needs ldd.
func TestGlibcParsers(t *testing.T) {
	banner := []byte("\x7fELF junk GNU C Library (Ubuntu GLIBC 2.31-0ubuntu9.9) stable release version 2.31.\nmore")
	if got := glibcFromLibc(banner); got != "2.31" {
		t.Fatalf("glibcFromLibc = %q", got)
	}
	header := "#define __GLIBC__ 2\n#define __GLIBC_MINOR__ 28\n"
	if got := parseGlibcHeader(header); got != "2.28" {
		t.Fatalf("parseGlibcHeader = %q", got)
	}
	if got := parseGlibcHeader("nothing here"); got != "" {
		t.Fatalf("parseGlibcHeader on junk = %q", got)
	}
}
