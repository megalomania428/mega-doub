// Package dump is documented in dump.go.
package dump

import (
	"errors"
	"path/filepath"
	"strings"
)

// upperHex are the digits of the %XX codes in the file names of the items.
const upperHex = "0123456789ABCDEF"

// errEmptyItem is the error of an item without a name: it has no file name.
var errEmptyItem = errors.New("the name of the item is empty")

// Form is a form of the artifact of an item in the directory of the source: the suffix
// after the encoded name of the item and whether the artifact is a directory.
type Form struct {
	Suffix string
	Dir    bool
}

// FileName returns the file name of the item without a suffix. The bytes out of
// [A-Za-z0-9._-] and a leading dot or underscore are encoded as %XX, so the names with a
// leading underscore stay free for the own files of the source.
//
// The last dot is encoded too when the name ends with a dot or with .part in any case:
// Create rejects such names, and some file systems drop a trailing dot.
func FileName(item string) (string, error) {
	if item == "" {
		return "", errEmptyItem
	}
	var b strings.Builder
	for i := 0; i < len(item); i++ {
		c := item[i]
		if plain(c) && (i > 0 || (c != '.' && c != '_')) {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(upperHex[c>>4])
		b.WriteByte(upperHex[c&0xf])
	}
	name := b.String()
	switch {
	case strings.HasSuffix(name, "."):
		name = name[:len(name)-1] + "%2E"
	case hasSuffixFold(name, partSuffix):
		cut := len(name) - len(partSuffix)
		name = name[:cut] + "%2E" + name[cut+1:]
	}
	return name, nil
}

// ItemName returns the item of a file name that FileName makes, and false for any other
// name, such as a name with a byte that FileName would encode or with a needless code.
func ItemName(name string) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(name); i++ {
		if name[i] != '%' {
			b.WriteByte(name[i])
			continue
		}
		if i+2 >= len(name) {
			return "", false
		}
		hi := strings.IndexByte(upperHex, name[i+1])
		lo := strings.IndexByte(upperHex, name[i+2])
		if hi < 0 || lo < 0 {
			return "", false
		}
		b.WriteByte(byte(hi<<4 | lo))
		i += 2
	}
	item := b.String()
	if encoded, err := FileName(item); err != nil || encoded != name {
		return "", false
	}
	return item, true
}

// Path returns the path of the artifact of the item in dir in the form.
func Path(dir, item string, form Form) (string, error) {
	name, err := FileName(item)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, name+form.Suffix), nil
}

// plain tells whether FileName keeps the byte c as it is after the first byte.
func plain(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' ||
		c == '.' || c == '_' || c == '-'
}
