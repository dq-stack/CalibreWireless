// Package library keeps the on-device book list in calibre's own USB format
// (metadata.calibre + driveinfo.calibre at the storage root), so books sent over
// USB and over Wi-Fi are one list. See docs/PROTOCOL.md §4.
package library

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
)

const (
	MetadataFile  = "metadata.calibre"
	DriveinfoFile = "driveinfo.calibre"
	// BooksDir is the only folder the Kindle indexes; every lpath lives under it.
	BooksDir = "documents"
)

// Book is calibre's metadata for one book, kept exactly as calibre sent it
// (numbers kept as json.Number so nothing is rounded on the way back).
type Book map[string]any

func (b Book) Str(k string) string {
	s, _ := b[k].(string)
	return s
}

func (b Book) LPath() string { return b.Str("lpath") }

// Library is the book list rooted at Root (/mnt/us on the Kindle).
type Library struct {
	Root  string
	Books []Book
	Drive map[string]any
}

// ThumbnailKey is the field holding calibre's cover thumbnail
// ([width, height, base64 JPEG]). It is never kept in memory or in
// metadata.calibre: with a few hundred books it makes the file tens of MB,
// and loading that runs the Kindle out of memory.
const ThumbnailKey = "thumbnail"

// Open reads the book list, dropping thumbnails as it goes.
func Open(root string) (*Library, error) {
	return OpenEach(root, nil)
}

// OpenEach is Open, but first calls thumb (if not nil) for every book that
// still carries a thumbnail, with the book's absolute path, so the caller can
// use the image (e.g. write a missing cover) before it is dropped. Books are
// decoded one at a time, so memory use stays low even for a large file
// written by an older version or by calibre's USB driver.
func OpenEach(root string, thumb func(abs string, b Book)) (*Library, error) {
	l := &Library{Root: root}
	err := readBooks(filepath.Join(root, MetadataFile), func(b Book) {
		if b[ThumbnailKey] != nil && thumb != nil {
			thumb(l.Abs(b.LPath()), b)
		}
		delete(b, ThumbnailKey)
		l.Books = append(l.Books, b)
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%s: %w", MetadataFile, err)
	}
	if err := readJSON(filepath.Join(root, DriveinfoFile), &l.Drive); err != nil && !errors.Is(err, os.ErrNotExist) {
		l.Drive = nil // a broken driveinfo is replaced, not fatal
	}
	if l.Drive == nil {
		l.Drive = map[string]any{}
	}
	if l.Drive["device_store_uuid"] == nil {
		l.Drive["device_store_uuid"] = newUUID()
	}
	return l, nil
}

// readBooks streams a JSON list of books from p, calling each per book.
// An empty file or a JSON null is an empty list.
func readBooks(p string, each func(Book)) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	d := json.NewDecoder(bufio.NewReaderSize(f, 64<<10))
	d.UseNumber()
	tok, err := d.Token()
	switch {
	case err == io.EOF:
		return nil
	case err != nil:
		return err
	case tok == nil:
		return nil
	case tok != json.Delim('['):
		return fmt.Errorf("expected a list, got %v", tok)
	}
	for d.More() {
		var b Book
		if err := d.Decode(&b); err != nil {
			return err
		}
		if b != nil {
			each(b)
		}
	}
	_, err = d.Token() // closing ]
	return err
}

func readJSON(p string, v any) error {
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return nil
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	return d.Decode(v)
}

func writeJSON(p string, v any) error {
	tmp := p + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(f)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	err = enc.Encode(v)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, p)
}

func (l *Library) Save() error {
	if l.Books == nil {
		l.Books = []Book{}
	}
	for _, b := range l.Books {
		delete(b, ThumbnailKey)
	}
	return writeJSON(filepath.Join(l.Root, MetadataFile), l.Books)
}

func (l *Library) SaveDrive() error {
	return writeJSON(filepath.Join(l.Root, DriveinfoFile), l.Drive)
}

func (l *Library) StoreUUID() string {
	s, _ := l.Drive["device_store_uuid"].(string)
	return s
}

// Index returns the position of the book with this lpath, or -1.
func (l *Library) Index(lpath string) int {
	for i, b := range l.Books {
		if b.LPath() == lpath {
			return i
		}
	}
	return -1
}

func (l *Library) Get(lpath string) Book {
	if i := l.Index(lpath); i >= 0 {
		return l.Books[i]
	}
	return nil
}

// Put adds or replaces a book, keyed by lpath. Its thumbnail is dropped, so
// use it (e.g. write the cover) before calling Put.
func (l *Library) Put(b Book) {
	delete(b, ThumbnailKey)
	if i := l.Index(b.LPath()); i >= 0 {
		l.Books[i] = b
		return
	}
	l.Books = append(l.Books, b)
}

func (l *Library) Remove(lpath string) Book {
	i := l.Index(lpath)
	if i < 0 {
		return nil
	}
	b := l.Books[i]
	l.Books = append(l.Books[:i], l.Books[i+1:]...)
	return b
}

// Prune drops entries whose file is gone (deleted on the Kindle itself).
func (l *Library) Prune() (removed int) {
	kept := l.Books[:0]
	for _, b := range l.Books {
		if _, err := os.Stat(l.Abs(b.LPath())); err == nil {
			kept = append(kept, b)
		} else {
			removed++
		}
	}
	l.Books = kept
	return removed
}

// RemoveEmptyDirs removes dir and its empty parents, stopping at documents/.
func (l *Library) RemoveEmptyDirs(dir string) {
	stop := filepath.Join(l.Root, BooksDir)
	for dir != stop && strings.HasPrefix(dir, stop+string(filepath.Separator)) {
		if os.Remove(dir) != nil { // fails if not empty
			return
		}
		dir = filepath.Dir(dir)
	}
}

// ErrUnsafePath is returned for lpaths that could escape the storage root.
var ErrUnsafePath = errors.New("unsafe file name")

// CleanLPath checks an lpath from calibre and forces it under documents/.
func CleanLPath(lpath string) (string, error) {
	lpath = strings.ReplaceAll(lpath, "\\", "/")
	if lpath == "" || strings.HasPrefix(lpath, "/") || strings.ContainsRune(lpath, 0) {
		return "", ErrUnsafePath
	}
	for _, part := range strings.Split(lpath, "/") {
		if part == ".." || part == "." || part == "" {
			return "", ErrUnsafePath
		}
	}
	if !strings.HasPrefix(lpath, BooksDir+"/") {
		lpath = BooksDir + "/" + lpath
	}
	return path.Clean(lpath), nil
}

// Abs maps an lpath to a real path under Root.
func (l *Library) Abs(lpath string) string {
	return filepath.Join(l.Root, filepath.FromSlash(lpath))
}

// Contained reports whether p (after resolving symlinks in its directory)
// is inside Root/documents.
func (l *Library) Contained(p string) bool {
	base, err := filepath.EvalSymlinks(filepath.Join(l.Root, BooksDir))
	if err != nil {
		return false
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(p))
	if err != nil {
		return false
	}
	return dir == base || strings.HasPrefix(dir, base+string(filepath.Separator))
}

// Space returns free and total bytes on the filesystem holding Root.
func (l *Library) Space() (free, total uint64) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(l.Root, &st); err != nil {
		return 0, 0
	}
	return uint64(st.Bavail) * uint64(st.Bsize), uint64(st.Blocks) * uint64(st.Bsize)
}

func newUUID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}
