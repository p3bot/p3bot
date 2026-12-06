// Package binfotest writes minimal executables carrying chosen Go build
// information, so tests exercise the real debug/buildinfo reader without
// compiling anything.
package binfotest

import (
	"bytes"
	"debug/buildinfo"
	"debug/elf"
	"encoding/binary"
	"runtime/debug"
	"testing"

	"github.com/p3bot/p3bot/internal/binfo"
)

// Exe returns a 64-bit little-endian ELF file whose .go.buildinfo section
// describes info. It reads back as info through binfo.Read but cannot run.
// Extra is appended to the module information as a build setting, so two
// binaries with the same info can still hash differently.
func Exe(t testing.TB, info binfo.Info, extra string) []byte {
	t.Helper()
	bi := debug.BuildInfo{
		Path: info.Package,
		Main: debug.Module{Path: info.Module, Version: info.Version, Sum: info.Sum},
	}
	if extra != "" {
		bi.Settings = []debug.BuildSetting{{Key: "p3bot.test", Value: extra}}
	}
	// The reader strips 16 bytes of framing from each end of the module text.
	const frame = "0123456789abcdef"
	mod := frame + bi.String() + frame

	var blob bytes.Buffer
	blob.WriteString("\xff Go buildinf:")
	blob.WriteByte(8)   // pointer size
	blob.WriteByte(0x2) // little endian, strings inline
	blob.Write(make([]byte, 16))
	for _, s := range []string{info.GoVersion, mod} {
		blob.Write(binary.AppendUvarint(nil, uint64(len(s))))
		blob.WriteString(s)
	}

	const (
		ehsize   = 64
		phsize   = 56
		shsize   = 64
		dataOff  = 128
		dataAddr = 0x1000
	)
	shstr := "\x00.go.buildinfo\x00.shstrtab\x00"
	strOff := uint64(dataOff + blob.Len())
	shOff := (strOff + uint64(len(shstr)) + 7) &^ 7

	var ident [16]byte
	copy(ident[:], elf.ELFMAG)
	ident[elf.EI_CLASS] = byte(elf.ELFCLASS64)
	ident[elf.EI_DATA] = byte(elf.ELFDATA2LSB)
	ident[elf.EI_VERSION] = byte(elf.EV_CURRENT)

	var out bytes.Buffer
	put := func(v any) {
		if err := binary.Write(&out, binary.LittleEndian, v); err != nil {
			t.Fatal(err)
		}
	}
	put(elf.Header64{
		Ident: ident, Type: uint16(elf.ET_EXEC), Machine: uint16(elf.EM_X86_64),
		Version: uint32(elf.EV_CURRENT), Phoff: ehsize, Shoff: shOff,
		Ehsize: ehsize, Phentsize: phsize, Phnum: 1, Shentsize: shsize, Shnum: 3, Shstrndx: 2,
	})
	put(elf.Prog64{
		Type: uint32(elf.PT_LOAD), Flags: uint32(elf.PF_R | elf.PF_W), Off: dataOff,
		Vaddr: dataAddr, Paddr: dataAddr, Filesz: uint64(blob.Len()), Memsz: uint64(blob.Len()), Align: 16,
	})
	out.Write(make([]byte, dataOff-out.Len()))
	out.Write(blob.Bytes())
	out.WriteString(shstr)
	out.Write(make([]byte, int(shOff)-out.Len()))
	put(elf.Section64{})
	put(elf.Section64{
		Name: 1, Type: uint32(elf.SHT_PROGBITS), Flags: uint64(elf.SHF_ALLOC | elf.SHF_WRITE),
		Addr: dataAddr, Off: dataOff, Size: uint64(blob.Len()), Addralign: 16,
	})
	put(elf.Section64{Name: 15, Type: uint32(elf.SHT_STRTAB), Off: strOff, Size: uint64(len(shstr)), Addralign: 1})

	b := out.Bytes()
	if _, err := buildinfo.Read(bytes.NewReader(b)); err != nil {
		t.Fatalf("crafted executable does not read back: %v", err)
	}
	return b
}
