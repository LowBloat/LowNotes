package backend

import (
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
)

// v0.5 keeps the pictures of a vault in an SQLite file. This reads the one table
// it has; every picture is checked against its name, so a mistake here, or a
// file in the middle of a change, can only leave some out.

const oldImages = ".lownotes/images.sqlite3"

// importOld copies pictures that are only in the database of v0.5, which stays
// as it is. It does nothing when the database did not change since the last time.
func (s *imageStore) importOld() {
	s.mu.Lock()
	defer s.mu.Unlock()
	path := filepath.Join(s.root, filepath.FromSlash(oldImages))
	stamp := [2][2]int64{fileStamp(path), fileStamp(path + "-journal")}
	if stamp == s.imported {
		return
	}
	s.imported = stamp
	if stamp[0] == [2]int64{} {
		return
	}
	copied, failed := 0, 0
	err := oldImagesIn(path, func(name string, size int64, read func() ([]byte, error)) {
		if !validImageName(name) || size > maxImageBytes || exists(s.path(name)) {
			return
		}
		data, err := read()
		if err == nil {
			_, err = s.add(name, data)
		}
		if err != nil {
			failed++
			return
		}
		copied++
	})
	if copied > 0 || failed > 0 || err != nil {
		slog.Info("images: read the database of v0.5", "copied", copied, "failed", failed, "error", err)
	}
}

var errOldImages = errors.New("the image database cannot be read")

func oldImagesIn(path string, visit func(name string, size int64, read func() ([]byte, error))) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	db, err := openOldDatabase(file)
	if err != nil {
		return err
	}
	var table uint32
	err = db.rows(1, func(c cell) error { // type, name, tbl_name, rootpage, sql
		if columns, err := db.columns(c); err == nil && len(columns) >= 4 {
			kind, _ := db.value(c, columns[0])
			name, _ := db.value(c, columns[1])
			if root, err := db.value(c, columns[3]); err == nil && string(kind) == "table" && string(name) == "images" {
				for _, b := range root {
					table = table<<8 | uint32(b)
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if table == 0 {
		return errOldImages
	}
	return db.rows(table, func(c cell) error { // name, data
		columns, err := db.columns(c)
		if err != nil {
			return err
		}
		if len(columns) != 2 || columns[0].size > 100 {
			return errOldImages
		}
		name, err := db.value(c, columns[0])
		if err != nil {
			return err
		}
		visit(string(name), columns[1].size, func() ([]byte, error) { return db.value(c, columns[1]) })
		return nil
	})
}

// oldDatabase reads tables: https://www.sqlite.org/fileformat2.html
type oldDatabase struct {
	file         io.ReaderAt
	page, usable int64
	pages        int64
}

// cell is a row: the part of it in the page, and where the rest begins.
type cell struct {
	size  int64
	local []byte
	next  uint32
}

// column says where in a row a value is.
type column struct{ at, size int64 }

func openOldDatabase(file *os.File) (*oldDatabase, error) {
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	header := make([]byte, 100)
	if _, err := file.ReadAt(header, 0); err != nil || string(header[:16]) != "SQLite format 3\x00" {
		return nil, errOldImages
	}
	page := int64(binary.BigEndian.Uint16(header[16:]))
	if page == 1 {
		page = 65536
	}
	if page < 512 || page&(page-1) != 0 || binary.BigEndian.Uint32(header[56:]) != 1 { // text as UTF-8
		return nil, errOldImages
	}
	db := &oldDatabase{file: file, page: page, usable: page - int64(header[20]), pages: info.Size() / page}
	if db.usable < 480 {
		return nil, errOldImages
	}
	return db, nil
}

func (d *oldDatabase) read(number uint32) ([]byte, error) {
	if number == 0 || int64(number) > d.pages {
		return nil, errOldImages
	}
	data := make([]byte, d.page)
	if _, err := d.file.ReadAt(data, (int64(number)-1)*d.page); err != nil {
		return nil, err
	}
	return data[:d.usable], nil
}

// rows visits the rows of the table that begins at a page.
func (d *oldDatabase) rows(root uint32, visit func(cell) error) error {
	seen := map[uint32]bool{}
	var walk func(number uint32) error
	walk = func(number uint32) error {
		page, err := d.read(number)
		if err != nil || seen[number] || len(seen) > 1<<20 {
			return errors.Join(errOldImages, err)
		}
		seen[number] = true
		header := page
		if number == 1 {
			header = page[100:]
		}
		count := int(binary.BigEndian.Uint16(header[3:]))
		pointers := header[8:]
		interior := header[0] == 5
		if interior {
			pointers = header[12:]
		} else if header[0] != 13 {
			return errOldImages
		}
		if len(pointers) < 2*count {
			return errOldImages
		}
		for i := range count {
			at := int(binary.BigEndian.Uint16(pointers[2*i:]))
			if at+4 > len(page) {
				return errOldImages
			}
			if interior {
				err = walk(binary.BigEndian.Uint32(page[at:]))
			} else if c, cellErr := d.cell(page[at:]); cellErr != nil {
				err = cellErr
			} else {
				err = visit(c)
			}
			if err != nil {
				return err
			}
		}
		if interior {
			return walk(binary.BigEndian.Uint32(header[8:]))
		}
		return nil
	}
	return walk(root)
}

func (d *oldDatabase) cell(data []byte) (cell, error) {
	size, data, ok := varint(data)
	if !ok || size < 0 || size > maxImageBytes+1000 {
		return cell{}, errOldImages
	}
	if _, data, ok = varint(data); !ok { // the row's number
		return cell{}, errOldImages
	}
	local := size
	if most := d.usable - 35; size > most {
		least := (d.usable-12)*32/255 - 23
		local = least + (size-least)%(d.usable-4)
		if local > most {
			local = least
		}
	}
	c := cell{size: size}
	if local < size {
		if int64(len(data)) < local+4 {
			return cell{}, errOldImages
		}
		c.next = binary.BigEndian.Uint32(data[local:])
	}
	if int64(len(data)) < local {
		return cell{}, errOldImages
	}
	c.local = data[:local]
	return c, nil
}

func (d *oldDatabase) columns(c cell) ([]column, error) {
	size, types, ok := varint(c.local)
	begin := int64(len(c.local) - len(types))
	if !ok || size < begin || size > int64(len(c.local)) {
		return nil, errOldImages
	}
	types = c.local[begin:size]
	var columns []column
	for at := size; len(types) > 0; {
		var kind int64
		if kind, types, ok = varint(types); !ok || kind < 0 {
			return nil, errOldImages
		}
		length := []int64{0, 1, 2, 3, 4, 6, 8, 8, 0, 0, 0, 0}[min(kind, 11)]
		if kind >= 12 {
			length = (kind - 12) / 2
		}
		if length > c.size-at {
			return nil, errOldImages
		}
		columns = append(columns, column{at, length})
		at += length
	}
	return columns, nil
}

func (d *oldDatabase) value(c cell, v column) ([]byte, error) {
	data := append(make([]byte, 0, v.at+v.size), c.local[:min(v.at+v.size, int64(len(c.local)))]...)
	for next := c.next; int64(len(data)) < v.at+v.size; {
		page, err := d.read(next)
		if err != nil {
			return nil, err
		}
		next = binary.BigEndian.Uint32(page)
		data = append(data, page[4:min(int64(len(page)), 4+v.at+v.size-int64(len(data)))]...)
	}
	return data[v.at:], nil
}

func varint(data []byte) (value int64, rest []byte, ok bool) {
	var n uint64
	for i, b := range data[:min(len(data), 9)] {
		if i == 8 {
			n = n<<8 | uint64(b)
		} else {
			n = n<<7 | uint64(b&0x7f)
		}
		if b < 0x80 || i == 8 {
			return int64(n), data[i+1:], n <= math.MaxInt64
		}
	}
	return 0, nil, false
}
