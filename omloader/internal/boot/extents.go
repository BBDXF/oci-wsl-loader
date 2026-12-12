package boot

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

// MaxStoreExtents bounds the dm-linear table built from a store file's physical extents.
const MaxStoreExtents = 4096

// Extent is one contiguous run of a file, in bytes (logical = offset in the file, physical = offset on the host fs device).
type Extent struct {
	Logical  uint64 `json:"l"`
	Physical uint64 `json:"p"`
	Length   uint64 `json:"n"`
	Flags    uint32 `json:"f,omitempty"`
}

const (
	fiemapLast       = 0x1
	fiemapDelalloc   = 0x4
	fiemapEncoded    = 0x8
	fiemapUnwritten  = 0x800
	fiemapNotAligned = 0x100
	fiemapInline     = 0x200
	fiemapShared     = 0x2000
)

// FileExtents queries FS_IOC_FIEMAP for path (with sync flag) and returns its extents plus the file size.
func FileExtents(path string) ([]Extent, int64, error) {
	ex, size, err := fiemapExtents(path)
	if err != nil && (errors.Is(err, syscall.EOPNOTSUPP) || errors.Is(err, syscall.ENOTTY) || errors.Is(err, syscall.EINVAL)) {
		if ex2, size2, err2 := fibmapExtents(path); err2 == nil {
			return ex2, size2, nil
		} else {
			return nil, 0, fmt.Errorf("%v; FIBMAP fallback: %v", err, err2)
		}
	}
	return ex, size, err
}

func fiemapExtents(path string) ([]Extent, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, 0, err
	}
	const cnt = 512
	var out []Extent
	var start uint64
	for {
		buf := make([]byte, 32+cnt*56)
		binary.LittleEndian.PutUint64(buf[0:], start)
		binary.LittleEndian.PutUint64(buf[8:], ^uint64(0)>>1)
		binary.LittleEndian.PutUint32(buf[16:], 1) // FIEMAP_FLAG_SYNC
		binary.LittleEndian.PutUint32(buf[24:], cnt)
		const FS_IOC_FIEMAP = 0xC020660B
		if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), FS_IOC_FIEMAP, uintptr(unsafe.Pointer(&buf[0]))); e != 0 {
			return nil, 0, fmt.Errorf("FIEMAP %s: %w", path, e)
		}
		n := int(binary.LittleEndian.Uint32(buf[20:]))
		if n == 0 {
			break
		}
		last := false
		for i := 0; i < n; i++ {
			b := buf[32+i*56:]
			e := Extent{Logical: binary.LittleEndian.Uint64(b[0:]), Physical: binary.LittleEndian.Uint64(b[8:]),
				Length: binary.LittleEndian.Uint64(b[16:]), Flags: binary.LittleEndian.Uint32(b[40:])}
			out = append(out, e)
			start = e.Logical + e.Length
			if e.Flags&fiemapLast != 0 {
				last = true
			}
		}
		if last || len(out) > MaxStoreExtents+cnt {
			break
		}
	}
	return out, st.Size(), nil
}

// ValidateExtents checks the list is a complete, fully written mapping of size bytes, merges adjacent runs,
// and returns the result in 512-byte sector units (Logical/Physical/Length are bytes on input and output).
func ValidateExtents(ex []Extent, size int64) ([]Extent, error) {
	if size <= 0 || size%512 != 0 {
		return nil, fmt.Errorf("store file size %d is not a positive multiple of 512", size)
	}
	var out []Extent
	var pos uint64
	for _, e := range ex {
		if e.Flags&(fiemapUnwritten|0x2|fiemapDelalloc|fiemapEncoded|fiemapInline|fiemapShared|fiemapNotAligned) != 0 {
			return nil, fmt.Errorf("extent at %d has unsupported flags %#x (unwritten/delalloc/encoded/inline/shared)", e.Logical, e.Flags)
		}
		if e.Logical != pos {
			return nil, fmt.Errorf("store file is sparse or unordered at offset %d (extent starts at %d)", pos, e.Logical)
		}
		if e.Physical%512 != 0 || e.Length%512 != 0 && e.Logical+e.Length < uint64(size) {
			return nil, fmt.Errorf("extent at %d not sector aligned", e.Logical)
		}
		pos += e.Length
		if n := len(out); n > 0 && out[n-1].Physical+out[n-1].Length == e.Physical {
			out[n-1].Length += e.Length
		} else {
			out = append(out, Extent{Logical: e.Logical, Physical: e.Physical, Length: e.Length})
		}
	}
	if pos < uint64(size) {
		return nil, fmt.Errorf("store file is sparse: only %d of %d bytes are allocated", pos, size)
	}
	// trim to whole sectors of size
	if pos > uint64(size) {
		out[len(out)-1].Length -= pos - uint64(size)
	}
	if len(out) > MaxStoreExtents {
		return nil, fmt.Errorf("store file has %d extents (max %d): too fragmented", len(out), MaxStoreExtents)
	}
	return out, nil
}

// LinearTable renders a dm-linear table for dev from validated extents.
func LinearTable(ex []Extent, dev string) string {
	s := ""
	for _, e := range ex {
		s += fmt.Sprintf("%d %d linear %s %d\n", e.Logical/512, e.Length/512, dev, e.Physical/512)
	}
	return s
}

// fibmapExtents maps path with FIBMAP (needs CAP_SYS_RAWIO); block*blocksize is the byte offset on the fs device.
func fibmapExtents(path string) ([]Extent, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, 0, err
	}
	var bs int32
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), 2, uintptr(unsafe.Pointer(&bs))); e != 0 { // FIGETBSZ
		return nil, 0, fmt.Errorf("FIGETBSZ %s: %w", path, e)
	}
	if bs <= 0 {
		return nil, 0, fmt.Errorf("FIGETBSZ %s: bad block size %d", path, bs)
	}
	bmap := func(i uint64) (uint64, error) {
		v := uint32(i) // FIBMAP: in/out int (32 bit)
		if i > 0xFFFFFFFF {
			return 0, fmt.Errorf("block %d too large for FIBMAP", i)
		}
		if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), 1, uintptr(unsafe.Pointer(&v))); e != 0 {
			return 0, fmt.Errorf("FIBMAP %s block %d: %w", path, i, e)
		}
		return uint64(v), nil
	}
	nb := (uint64(st.Size()) + uint64(bs) - 1) / uint64(bs)
	ex, err := bmapExtents(nb, uint64(bs), bmap, MaxStoreExtents+1)
	if err != nil {
		return nil, 0, err
	}
	return ex, st.Size(), nil
}

// bmapExtents builds extents from a per-block map function using galloping + binary search for run ends
// (O(log n) calls per contiguous run). A 0 result is a hole and an error. Runs longer than the file are clipped.
func bmapExtents(nb, bs uint64, bmap func(uint64) (uint64, error), maxRuns int) ([]Extent, error) {
	var out []Extent
	for i := uint64(0); i < nb; {
		p0, err := bmap(i)
		if err != nil {
			return nil, err
		}
		if p0 == 0 {
			return nil, fmt.Errorf("store file has a hole at block %d (not fully allocated)", i)
		}
		ok := func(l uint64) (bool, error) { // is block i+l-1 at p0+l-1 ?
			p, err := bmap(i + l - 1)
			return p == p0+l-1 && p != 0, err
		}
		good, bad := uint64(1), uint64(0)
		for i+good < nb {
			l := good * 2
			if l > nb-i {
				l = nb - i
			}
			m, err := ok(l)
			if err != nil {
				return nil, err
			}
			if !m {
				bad = l
				break
			}
			good = l
		}
		for bad != 0 && bad-good > 1 {
			mid := good + (bad-good)/2
			m, err := ok(mid)
			if err != nil {
				return nil, err
			}
			if m {
				good = mid
			} else {
				bad = mid
			}
		}
		out = append(out, Extent{Logical: i * bs, Physical: p0 * bs, Length: good * bs})
		if len(out) > maxRuns {
			return nil, fmt.Errorf("store file has more than %d extents: too fragmented", maxRuns)
		}
		i += good
	}
	return out, nil
}
