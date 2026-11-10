package link

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const archiveMagic = "!<arch>\n"

// IsArchive reports whether data is an ar archive.
func IsArchive(data []byte) bool {
	return strings.HasPrefix(string(data[:min(len(data), 8)]), archiveMagic)
}

type member struct {
	name string
	data []byte
}

// parseArchive returns an archive's members, skipping its symbol index: every
// member's own symbol table is read instead.
func parseArchive(name string, data []byte) ([]member, error) {
	const headerSize = 60
	var members []member
	var longNames []byte
	for pos := len(archiveMagic); pos < len(data); {
		if len(data)-pos < headerSize {
			return nil, &ParseError{name, "truncated archive header"}
		}
		header := data[pos : pos+headerSize]
		if string(header[58:60]) != "`\n" {
			return nil, &ParseError{name, "malformed archive header"}
		}
		size, err := strconv.ParseUint(strings.TrimSpace(string(header[48:58])), 10, 32)
		if err != nil || size > uint64(len(data)-pos-headerSize) {
			return nil, &ParseError{name, "bad archive member size"}
		}
		body := data[pos+headerSize : pos+headerSize+int(size)]
		id := strings.TrimRight(string(header[:16]), " ")
		pos += headerSize + int(size)
		pos += pos & 1
		switch {
		case id == "/" || id == "__.SYMDEF" || id == "/SYM64/":
		case id == "//":
			longNames = body
		default:
			member := member{name: strings.TrimSuffix(id, "/"), data: body}
			if strings.HasPrefix(id, "/") && len(id) > 1 {
				offset, err := strconv.Atoi(id[1:])
				if err != nil || offset >= len(longNames) {
					return nil, &ParseError{name, fmt.Sprintf("bad long member name %q", id)}
				}
				rest := string(longNames[offset:])
				if end := strings.IndexByte(rest, '\n'); end >= 0 {
					rest = rest[:end]
				}
				member.name = strings.TrimSuffix(rest, "/")
			}
			members = append(members, member)
		}
	}
	return members, nil
}

// errThin reports the one archive form that cannot be read standalone.
var errThin = errors.New("thin archives are not supported")
