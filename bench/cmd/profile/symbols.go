package main

import (
	"debug/elf"
	"errors"
	"fmt"
	"slices"

	"github.com/google/pprof/profile"
)

// The names of what a profile lacks and [symbolize] adds: kernelFrame stands below the instruction that
// called the system, and each function of C has fileOfC as its file.
const (
	kernelFrame = "[kernel]"
	fileOfC     = "C"
)

// binary is an ELF file, by whose symbols and code the addresses of a profile get their functions.
type binary struct {
	*elf.File
	// symbols of functions, by their addresses.
	symbols []elf.Symbol
}

func openBinary(path string) (*binary, error) {
	f, err := elf.Open(path)
	if err != nil {
		return nil, err
	}
	b := &binary{File: f}
	// A shared library that is stripped has only those of the dynamic table.
	for _, read := range []func() ([]elf.Symbol, error){f.Symbols, f.DynamicSymbols} {
		symbols, err := read()
		if err != nil && !errors.Is(err, elf.ErrNoSymbols) {
			return nil, errors.Join(fmt.Errorf("the symbols of %v: %w", path, err), f.Close())
		}
		for _, s := range symbols {
			if elf.ST_TYPE(s.Info) == elf.STT_FUNC && s.Value != 0 {
				b.symbols = append(b.symbols, s)
			}
		}
	}
	slices.SortStableFunc(b.symbols, func(x, y elf.Symbol) int {
		switch {
		case x.Value < y.Value:
			return -1
		case x.Value > y.Value:
			return 1
		}
		return 0
	})
	return b, nil
}

// at gives the address in the file for one of the process, by the mapping.
func (b *binary) at(m *profile.Mapping, address uint64) uint64 {
	if b.Type == elf.ET_EXEC {
		return address
	}
	offset := address - m.Start + m.Offset
	for _, p := range b.Progs {
		if p.Type == elf.PT_LOAD && offset >= p.Off && offset < p.Off+p.Filesz {
			return offset - p.Off + p.Vaddr
		}
	}
	return 0
}

// function whose code holds the address, or "".
func (b *binary) function(address uint64) string {
	i, found := slices.BinarySearchFunc(b.symbols, address, func(s elf.Symbol, a uint64) int {
		switch {
		case s.Value < a:
			return -1
		case s.Value > a:
			return 1
		}
		return 0
	})
	if !found {
		i--
	}
	if i < 0 {
		return ""
	}
	s := b.symbols[i]
	if s.Size > 0 && address >= s.Value+s.Size {
		return ""
	}
	return s.Name
}

// callsSystem says whether the instruction that ended at the address, or a byte after it, calls the
// system. A thread that the profiler's signal finds in the kernel is at such an address.
func (b *binary) callsSystem(address uint64) bool {
	call := []byte{0x0f, 0x05}
	if b.Machine == elf.EM_AARCH64 {
		call = []byte{0x01, 0x00, 0x00, 0xd4}
	}
	for _, end := range []uint64{address, address + 1} {
		start := end - uint64(len(call))
		for _, p := range b.Progs {
			if p.Type != elf.PT_LOAD || start < p.Vaddr || end > p.Vaddr+p.Filesz {
				continue
			}
			code := make([]byte, len(call))
			if _, err := p.ReadAt(code, int64(start-p.Vaddr)); err == nil && slices.Equal(code, call) {
				return true
			}
		}
	}
	return false
}

// symbolize gives the frames of C in the CPU profile their functions, and each sample that was taken in
// the kernel a frame for it, so that what stands above the kernel is not taken for the work of a wrapper.
func symbolize(p *profile.Profile) error {
	binaries := map[string]*binary{}
	defer func() {
		for _, b := range binaries {
			if b != nil {
				_ = b.Close()
			}
		}
	}()
	of := func(m *profile.Mapping) *binary {
		if m == nil || m.File == "" || m.File[0] != '/' {
			return nil
		}
		b, ok := binaries[m.File]
		if !ok {
			// What cannot be opened keeps its addresses, such as the vDSO.
			b, _ = openBinary(m.File)
			binaries[m.File] = b
		}
		return b
	}
	functions := map[string]*profile.Function{}
	function := func(name string) *profile.Function {
		f, ok := functions[name]
		if !ok {
			f = &profile.Function{ID: uint64(len(p.Function) + 1), Name: name, SystemName: name, Filename: fileOfC}
			functions[name] = f
			p.Function = append(p.Function, f)
		}
		return f
	}
	inKernel := map[*profile.Location]bool{}
	for _, l := range p.Location {
		b := of(l.Mapping)
		if b == nil {
			continue
		}
		address := b.at(l.Mapping, l.Address)
		inKernel[l] = b.callsSystem(address)
		if len(l.Line) == 0 || l.Line[0].Function == nil || l.Line[0].Function.Name == "" {
			name := b.function(address)
			if name == "" {
				name = fmt.Sprintf("[%v]", l.Mapping.File)
			}
			l.Line = []profile.Line{{Function: function(name)}}
		}
	}
	kernel := &profile.Location{ID: uint64(len(p.Location) + 1), Line: []profile.Line{{Function: function(kernelFrame)}}}
	p.Location = append(p.Location, kernel)
	for _, s := range p.Sample {
		if len(s.Location) > 0 && inKernel[s.Location[0]] {
			s.Location = append([]*profile.Location{kernel}, s.Location...)
		}
	}
	for _, m := range p.Mapping {
		m.HasFunctions = true
	}
	return p.CheckValid()
}
