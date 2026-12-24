package local

import (
	"bytes"
	"debug/pe"
	"encoding/binary"
)

// FakePE builds a minimal 64-bit executable with the given sections, for tests.
func FakePE(sections ...string) []byte {
	var b bytes.Buffer
	b.WriteString("MZ")
	b.Write(make([]byte, 58))
	_ = binary.Write(&b, binary.LittleEndian, uint32(64))
	b.WriteString("PE\x00\x00")
	oh := pe.OptionalHeader64{Magic: 0x20b, NumberOfRvaAndSizes: 16}
	_ = binary.Write(&b, binary.LittleEndian, pe.FileHeader{Machine: pe.IMAGE_FILE_MACHINE_AMD64,
		NumberOfSections: uint16(len(sections)), SizeOfOptionalHeader: uint16(binary.Size(oh)), Characteristics: 0x22})
	_ = binary.Write(&b, binary.LittleEndian, oh)
	for i, s := range sections {
		h := pe.SectionHeader32{VirtualSize: 512, VirtualAddress: uint32(4096 * (i + 1)), SizeOfRawData: 512, PointerToRawData: 1024, Characteristics: 0x60000020}
		copy(h.Name[:], s)
		_ = binary.Write(&b, binary.LittleEndian, h)
	}
	b.Write(make([]byte, 40<<10))
	return b.Bytes()
}
