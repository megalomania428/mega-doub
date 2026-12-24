// cspell:ignore bufferless demultiplexer demux metadatas mongodump mongox oplog

// Package mongo is documented in mongo.go.
package mongo

import (
	"encoding/json"
	"errors"
	"hash/crc64"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/mongodb/mongo-tools/common/archive"
	"github.com/mongodb/mongo-tools/common/db"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/megalomania428/mega-doub/engine/pkg/mongox"
	"github.com/megalomania428/mega-doub/pkg/artifact"
)

// serverVersion handles the fallback written by mongodump when buildInfo fails.
func serverVersion(s string) (db.Version, error) {
	if s == "unknown" {
		return db.Version{}, nil
	}
	v, err := db.StrToVersion(s)
	if err != nil {
		return db.Version{}, errors.New("invalid dump server version")
	}
	return v, nil
}

// checkArchive opens a synchronous sink for every declared stream. A parser alone
// accepts EOF between blocks, including before the final checksum blocks.
func checkArchive(in input) error {
	logger := mongox.NewLogger(nil)
	p := archive.Prelude{GravesLog: logger}
	readErr := p.Read(&in)
	if in.readErr != nil {
		return in.readErr
	}
	if p.Header == nil {
		return errors.New("invalid archive prelude")
	}
	format := p.Header.FormatVersion
	if readErr != nil && format == "" {
		format = headerVersion(in)
	}
	if format != "" && format != "0.1" {
		return artifact.ErrUnsupported
	}
	if readErr != nil || format == "" {
		return errors.New("invalid archive prelude")
	}
	version, err := serverVersion(p.Header.ServerVersion)
	if err != nil {
		return err
	}
	seen := make(map[string]bool)
	for _, m := range p.NamespaceMetadatas {
		if err := in.ctx.Err(); err != nil {
			return err
		}
		if m.Collection == "" || (m.Database == "" && m.Collection != "oplog") ||
			!validName(m.Database) || !validName(m.Collection) ||
			strings.Contains(m.Database, ".") {
			return errors.New("invalid archive namespace")
		}
		ns := m.Database + "." + m.Collection
		if seen[ns] {
			return errors.New("duplicate archive namespace")
		}
		seen[ns] = true
		if m.Metadata != "" {
			var meta metadata
			if !utf8.ValidString(m.Metadata) ||
				json.Unmarshal([]byte(m.Metadata), &meta) != nil ||
				meta.name() != m.Collection {
				return errors.New("invalid archive metadata")
			}
		}
	}
	demux := archive.CreateDemux(version, p.NamespaceMetadatas, &in, false)
	demux.GravesLog = logger
	if len(demux.NamespaceStatus) != len(seen) {
		return errors.New("duplicate archive stream")
	}
	for ns := range demux.NamespaceStatus {
		demux.Open(ns, &stream{})
	}
	parser := archive.Parser{In: &in}
	if parser.ReadAllBlocks(blocks{demux}) != nil {
		if in.readErr != nil {
			return in.readErr
		}
		return errors.New("invalid archive stream or checksum")
	}
	return nil
}

// A changed field before version can stop the typed decoder. Prelude.Read has
// already checked the four magic bytes and reached the header in this case.
func headerVersion(in input) string {
	r := io.NewSectionReader(in.file, 4, db.MaxBSONSize)
	source := db.NewBufferlessBSONSource(io.NopCloser(r))
	raw := bson.Raw(source.LoadNext())
	if raw == nil || raw.Validate() != nil {
		return ""
	}
	version, _ := raw.Lookup("version").StringValueOK()
	return version
}

// The demultiplexer joins database and collection with a dot. Only the
// collection may contain dots, otherwise a different split can match too.
type blocks struct{ *archive.Demultiplexer }

func (b blocks) HeaderBSON(data []byte) error {
	var h archive.NamespaceHeader
	if bson.Unmarshal(data, &h) != nil || strings.Contains(h.Database, ".") {
		return errors.New("invalid archive block header")
	}
	return b.Demultiplexer.HeaderBSON(data)
}

// stream holds only the running checksum, including for an empty collection.
type stream struct{ sum uint64 }

var table = crc64.MakeTable(crc64.ECMA)

// Write receives one complete document, not arbitrary chunks of the file.
func (s *stream) Write(p []byte) (int, error) {
	if err := document(p); err != nil {
		return 0, err
	}
	s.sum = crc64.Update(s.sum, table, p)
	return len(p), nil
}

// End needs no cleanup: the demultiplexer owns the input.
func (*stream) End() {}

// Sum64 opts in to CRC verification by the demultiplexer.
func (s *stream) Sum64() (uint64, bool) { return s.sum, true }
