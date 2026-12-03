// Command appicon turns the SoundDock logo into the desktop app's icons: a
// Windows resource object (linked into the .exe by go build) and a Mac .icns
// for the .app bundle. The Docker build runs it before building the app.
//
//	go run ./cmd/sounddock-desktop/appicon -in logo.png -syso out.syso -icns out.icns
package main

import (
	"bytes"
	"encoding/binary"
	"flag"
	"fmt"
	"image"
	"image/png"
	"log"
	"os"

	"golang.org/x/image/draw"
)

func main() {
	in := flag.String("in", "", "square PNG logo, 256px or larger")
	syso := flag.String("syso", "", "Windows amd64 resource object to write")
	icns := flag.String("icns", "", "Mac icon file to write")
	flag.Parse()
	src, err := readPNG(*in)
	if err != nil {
		log.Fatal(err)
	}
	if *syso != "" {
		var imgs [][]byte
		var sizes []int
		for _, n := range []int{16, 24, 32, 48, 64, 128, 256} {
			b, err := pngAt(src, n)
			if err != nil {
				log.Fatal(err)
			}
			imgs, sizes = append(imgs, b), append(sizes, n)
		}
		if err := os.WriteFile(*syso, windowsIconObject(imgs, sizes), 0o644); err != nil {
			log.Fatal(err)
		}
	}
	if *icns != "" {
		out, err := macIcns(src)
		if err != nil {
			log.Fatal(err)
		}
		if err := os.WriteFile(*icns, out, 0o644); err != nil {
			log.Fatal(err)
		}
	}
}

func readPNG(path string) (image.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if b := img.Bounds(); b.Dx() != b.Dy() || b.Dx() < 256 {
		return nil, fmt.Errorf("%s: want a square PNG of at least 256px, got %dx%d", path, b.Dx(), b.Dy())
	}
	return img, nil
}

func pngAt(src image.Image, n int) ([]byte, error) {
	dst := image.NewNRGBA(image.Rect(0, 0, n, n))
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Src, nil)
	var buf bytes.Buffer
	if err := png.Encode(&buf, dst); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// macIcns holds PNG images, which macOS reads for these sizes.
func macIcns(src image.Image) ([]byte, error) {
	var body bytes.Buffer
	for _, e := range []struct {
		typ string
		n   int
	}{{"ic07", 128}, {"ic08", 256}, {"ic09", 512}} {
		b, err := pngAt(src, e.n)
		if err != nil {
			return nil, err
		}
		body.WriteString(e.typ)
		_ = binary.Write(&body, binary.BigEndian, uint32(8+len(b)))
		body.Write(b)
	}
	var out bytes.Buffer
	out.WriteString("icns")
	_ = binary.Write(&out, binary.BigEndian, uint32(8+body.Len()))
	out.Write(body.Bytes())
	return out.Bytes(), nil
}

const (
	rtIcon      = 3
	rtGroupIcon = 14
	langEnUS    = 0x0409
)

// windowsIconObject writes a COFF object with one .rsrc section holding the
// icon images (RT_ICON) and the icon group (RT_GROUP_ICON) that Explorer and
// the taskbar use. go build links any *_windows_amd64.syso in the package.
func windowsIconObject(imgs [][]byte, sizes []int) []byte {
	// The icon group: which images make up the app icon.
	var grp bytes.Buffer
	le := func(w *bytes.Buffer, v any) { _ = binary.Write(w, binary.LittleEndian, v) }
	le(&grp, uint16(0))
	le(&grp, uint16(1))
	le(&grp, uint16(len(imgs)))
	for i, b := range imgs {
		dim := uint8(sizes[i])
		if sizes[i] >= 256 {
			dim = 0
		}
		grp.Write([]byte{dim, dim, 0, 0})
		le(&grp, uint16(1))
		le(&grp, uint16(32))
		le(&grp, uint32(len(b)))
		le(&grp, uint16(i+1))
	}

	// Leaves in tree order: RT_ICON 1..n, then RT_GROUP_ICON 1.
	type leaf struct{ data []byte }
	leaves := make([]leaf, 0, len(imgs)+1)
	for _, b := range imgs {
		leaves = append(leaves, leaf{b})
	}
	leaves = append(leaves, leaf{grp.Bytes()})

	const dirSize, entrySize, dataEntrySize = 16, 8, 16
	dirLen := func(n int) int { return dirSize + n*entrySize }
	// Layout: root, type dirs, name dirs (one per leaf), data entries, data.
	root := 0
	iconTypeDir := root + dirLen(2)
	groupTypeDir := iconTypeDir + dirLen(len(imgs))
	nameDirs := groupTypeDir + dirLen(1)
	dataEntries := nameDirs + len(leaves)*dirLen(1)
	dataStart := dataEntries + len(leaves)*dataEntrySize
	dataOff := make([]int, len(leaves))
	off := dataStart
	for i, l := range leaves {
		off = align8(off)
		dataOff[i] = off
		off += len(l.data)
	}
	sec := make([]byte, align8(off))
	put32 := func(at int, v uint32) { binary.LittleEndian.PutUint32(sec[at:], v) }
	put16 := func(at int, v uint16) { binary.LittleEndian.PutUint16(sec[at:], v) }
	dir := func(at, ids int) { put16(at+14, uint16(ids)) }
	entry := func(at, i int, id uint32, target int, sub bool) {
		e := at + dirSize + i*entrySize
		put32(e, id)
		v := uint32(target)
		if sub {
			v |= 0x80000000
		}
		put32(e+4, v)
	}
	dir(root, 2)
	entry(root, 0, rtIcon, iconTypeDir, true)
	entry(root, 1, rtGroupIcon, groupTypeDir, true)
	dir(iconTypeDir, len(imgs))
	for i := range imgs {
		entry(iconTypeDir, i, uint32(i+1), nameDirs+i*dirLen(1), true)
	}
	dir(groupTypeDir, 1)
	entry(groupTypeDir, 0, 1, nameDirs+len(imgs)*dirLen(1), true)
	var relocs []int
	for i, l := range leaves {
		nd := nameDirs + i*dirLen(1)
		de := dataEntries + i*dataEntrySize
		dir(nd, 1)
		entry(nd, 0, langEnUS, de, false)
		put32(de, uint32(dataOff[i])) // an RVA once linked: relocated below
		put32(de+4, uint32(len(l.data)))
		relocs = append(relocs, de)
		copy(sec[dataOff[i]:], l.data)
	}

	// COFF: header, one section header, section data, relocations, symbols.
	const fileHdr, secHdr, relocSize = 20, 40, 10
	rawAt := fileHdr + secHdr
	relocAt := rawAt + len(sec)
	symAt := relocAt + len(relocs)*relocSize
	var out bytes.Buffer
	le(&out, uint16(0x8664)) // AMD64
	le(&out, uint16(1))
	le(&out, uint32(0))
	le(&out, uint32(symAt))
	le(&out, uint32(1))
	le(&out, uint16(0))
	le(&out, uint16(0))
	out.WriteString(".rsrc\x00\x00\x00")
	le(&out, uint32(0))
	le(&out, uint32(0))
	le(&out, uint32(len(sec)))
	le(&out, uint32(rawAt))
	le(&out, uint32(relocAt))
	le(&out, uint32(0))
	le(&out, uint16(len(relocs)))
	le(&out, uint16(0))
	le(&out, uint32(0x40000040)) // initialized data, readable
	out.Write(sec)
	for _, at := range relocs {
		le(&out, uint32(at))
		le(&out, uint32(0))
		le(&out, uint16(3)) // IMAGE_REL_AMD64_ADDR32NB
	}
	out.WriteString(".rsrc\x00\x00\x00")
	le(&out, uint32(0))
	le(&out, int16(1))
	le(&out, uint16(0))
	out.WriteByte(3) // static
	out.WriteByte(0)
	le(&out, uint32(4)) // empty string table
	return out.Bytes()
}

func align8(n int) int { return (n + 7) &^ 7 }
