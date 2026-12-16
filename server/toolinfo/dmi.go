package toolinfo

import (
	"os"
	"regexp"
	"strconv"
	"strings"
)

// smbiosTable is where the kernel exposes the SMBIOS structures. Reading it is
// enough for the machine's own description; dmidecode adds nothing and is often
// not installed.
const smbiosTable = "/sys/firmware/dmi/tables/DMI"

// smbiosStruct is one SMBIOS structure: its type, the formatted area and the
// string table that follows it.
type smbiosStruct struct {
	Type    byte
	Fields  []byte
	Strings []string
}

// String returns the formatted string referenced by a 1-based index, which is
// how every SMBIOS string field works.
func (s smbiosStruct) String(index byte) string {
	if index == 0 || int(index) > len(s.Strings) {
		return ""
	}
	return s.Strings[index-1]
}

// parseSMBIOS walks the raw structure table: a 4-byte header, a formatted area
// of length-4 bytes, then NUL-terminated strings ending in a second NUL.
func parseSMBIOS(data []byte) []smbiosStruct {
	var out []smbiosStruct
	for offset := 0; offset+4 <= len(data); {
		typ := data[offset]
		length := int(data[offset+1])
		if typ == 127 || length < 4 || offset+length > len(data) {
			break
		}
		item := smbiosStruct{Type: typ, Fields: data[offset+4 : offset+length]}
		cursor := offset + length
		for cursor < len(data) {
			end := cursor
			for end < len(data) && data[end] != 0 {
				end++
			}
			if end == cursor {
				// Empty string ends the table for this structure.
				cursor = end + 1
				break
			}
			item.Strings = append(item.Strings, string(data[cursor:end]))
			cursor = end + 1
		}
		out = append(out, item)
		offset = cursor
	}
	return out
}

func readSMBIOS() []smbiosStruct {
	data, err := os.ReadFile(smbiosTable)
	if err != nil {
		return nil
	}
	return parseSMBIOS(data)
}

// smbiosModules reads the installed memory modules (type 17), which is the only
// way to learn the part number and speed of a DIMM.
func smbiosModules() ([]MemoryModule, string) {
	table := readSMBIOS()
	if table == nil {
		return nil, smbiosTable + " not readable (container or no DMI)"
	}
	return modulesFromTable(table)
}

// modulesFromTable is the parser on its own, so a test can feed it a fixture.
func modulesFromTable(table []smbiosStruct) ([]MemoryModule, string) {
	var out []MemoryModule
	for _, item := range table {
		if item.Type != 17 || len(item.Fields) < 0x15 {
			continue
		}
		size := int64(binaryWord(item.Fields, 0x0C))
		switch {
		case size == 0x7FFF:
			// The plain field tops out at 32767 MiB: the real size moved to the
			// extended field, in MiB.
			extended := int64(0)
			if len(item.Fields) >= 0x20 {
				extended = int64(binaryDWord(item.Fields, 0x1C)) & 0x7FFFFFFF
			}
			if extended == 0 {
				continue
			}
			size = extended * 1024 * 1024
		case size == 0xFFFF || size == 0:
			continue // slot empty or size unknown
		case size&0x8000 != 0:
			size = (size & 0x7FFF) * 1024 // KiB
		default:
			size = size * 1024 * 1024 // MiB
		}
		module := MemoryModule{
			Manufacturer: strings.TrimSpace(item.String(item.Fields[0x16])),
			PartNumber:   strings.TrimSpace(item.String(item.Fields[0x19])),
			SizeBytes:    size,
			SpeedMHz:     int(binaryWord(item.Fields, 0x14)),
			Type:         memoryTypeName(item.Fields[0x11]),
		}
		if module.SizeBytes > 0 {
			out = append(out, module)
		}
	}
	if len(out) == 0 {
		return nil, "no populated memory device in SMBIOS"
	}
	return out, ""
}

// smbiosSystemPath is kept separate from the module parser: it answers "which
// hypervisor", which the virt section needs.
func smbiosSystem() (vendor, product, version string, ok bool) {
	for _, item := range readSMBIOS() {
		if item.Type != 1 || len(item.Fields) < 4 {
			continue
		}
		return strings.TrimSpace(item.String(item.Fields[0])),
			strings.TrimSpace(item.String(item.Fields[1])),
			strings.TrimSpace(item.String(item.Fields[2])), true
	}
	return "", "", "", false
}

func binaryWord(fields []byte, offset int) uint16 {
	if offset+2 > len(fields) {
		return 0
	}
	return uint16(fields[offset]) | uint16(fields[offset+1])<<8
}

func binaryDWord(fields []byte, offset int) uint32 {
	if offset+4 > len(fields) {
		return 0
	}
	return uint32(fields[offset]) | uint32(fields[offset+1])<<8 |
		uint32(fields[offset+2])<<16 | uint32(fields[offset+3])<<24
}

// memoryTypeName maps the SMBIOS memory type codes worth naming.
func memoryTypeName(code byte) string {
	switch code {
	case 0x12:
		return "DDR"
	case 0x13:
		return "DDR2"
	case 0x18:
		return "DDR3"
	case 0x1A:
		return "DDR4"
	case 0x22:
		return "DDR5"
	case 0x1D:
		return "LPDDR4"
	default:
		return ""
	}
}

var (
	glibcBanner = regexp.MustCompile(`release version (\d+\.\d+(?:\.\d+)?)`)
	glibcMajor  = regexp.MustCompile(`#define\s+__GLIBC__\s+(\d+)`)
	glibcMinor  = regexp.MustCompile(`#define\s+__GLIBC_MINOR__\s+(\d+)`)
)

// glibcFromLibc reads the version out of libc's own banner, which is present in
// every glibc build.
func glibcFromLibc(data []byte) string {
	if m := glibcBanner.FindSubmatch(data); m != nil {
		return string(m[1])
	}
	return ""
}

// parseGlibcHeader reads the compile-time version from gnu/libc-version.h.
func parseGlibcHeader(data string) string {
	major := glibcMajor.FindStringSubmatch(data)
	minor := glibcMinor.FindStringSubmatch(data)
	if major == nil || minor == nil {
		return ""
	}
	maj, _ := strconv.Atoi(major[1])
	min, _ := strconv.Atoi(minor[1])
	return strconv.Itoa(maj) + "." + strconv.Itoa(min)
}
