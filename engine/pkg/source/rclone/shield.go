// cspell:ignore Metadataer Tierer

// Package rclone is documented in rclone.go.
package rclone

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/hash"
)

// The shields keep every optional interface of the entries.
var (
	_ fs.FullObject    = (*shieldObject)(nil)
	_ fs.FullDirectory = (*shieldDir)(nil)
	_ fs.ParentIDer    = (*shieldObject)(nil)
)

// panicPrefix starts the text of the error of a panic of rclone.
const panicPrefix = "panic in rclone: "

// panicError returns the error of a panic with the value v: its text without the stack.
func panicError(v any) error {
	return errors.New(panicPrefix + fmt.Sprint(v))
}

// shield is the source Fs of an attempt. A panic in a call of the backend on the Fs, the
// functions of its features, its objects, directories and readers, also in a worker
// goroutine of rclone, becomes the error of the call; a call without an error returns
// the zero value. The first panic is kept and stops the attempt. The Fs and the objects
// that UnWrap and WrapFs return are shielded too, with the same first panic; the
// objects, directories and Fs that go into the backend are passed unwrapped. The
// optional interfaces of the objects and the directories stay: without one of the
// wrapped entry a getter returns the zero value, a setter fs.ErrorNotImplemented. Not
// covered: the goroutines of the backend itself and the callbacks that the backend calls
// in them.
type shield struct {
	fs.Fs
	features *fs.Features
	stop     context.CancelFunc
	root     *shield // the shield of the attempt that keeps the first panic
	mu       sync.Mutex
	first    error
}

// newShield returns the shield of f; stop cancels the context of the attempt.
func newShield(f fs.Fs, stop context.CancelFunc) *shield {
	s := &shield{Fs: f, stop: stop}
	s.root = s
	s.init()
	return s
}

// init shields the features of the wrapped Fs.
func (s *shield) init() {
	features := shielded(s, func() fs.Features { return *s.Fs.Features() })
	s.features = &features
	s.shieldFeatures(s.features)
}

// wrapFs returns the shield of f with the first panic of s, nil for nil.
func (s *shield) wrapFs(f fs.Fs) fs.Fs {
	if f == nil {
		return nil
	}
	child := &shield{Fs: f, stop: s.stop, root: s.root}
	child.init()
	return child
}

// shieldFeatures replaces each function of f with the one that catches a panic; the
// objects and the directories that a function returns are shielded.
func (s *shield) shieldFeatures(f *fs.Features) {
	s.shieldChanges(f)
	s.shieldWraps(f)
	s.shieldPuts(f)
	s.shieldListings(f)
	s.shieldServices(f)
}

// shieldChanges shields the functions of f that change the Fs as a whole.
func (s *shield) shieldChanges(f *fs.Features) {
	if purge := f.Purge; purge != nil {
		f.Purge = func(ctx context.Context, dir string) error {
			return s.try(func() error { return purge(ctx, dir) })
		}
	}
	if cp := f.Copy; cp != nil {
		f.Copy = func(ctx context.Context, src fs.Object, remote string) (fs.Object,
			error) {
			o, err := shieldedErr(s, func() (fs.Object, error) {
				return cp(ctx, unwrapObject(src), remote)
			})
			return s.wrapObject(o), err
		}
	}
	if move := f.Move; move != nil {
		f.Move = func(ctx context.Context, src fs.Object, remote string) (fs.Object,
			error) {
			o, err := shieldedErr(s, func() (fs.Object, error) {
				return move(ctx, unwrapObject(src), remote)
			})
			return s.wrapObject(o), err
		}
	}
	if dirMove := f.DirMove; dirMove != nil {
		f.DirMove = func(ctx context.Context, src fs.Fs, srcRemote,
			dstRemote string) error {
			return s.try(func() error {
				return dirMove(ctx, unwrapFs(src), srcRemote, dstRemote)
			})
		}
	}
	if mkdir := f.MkdirMetadata; mkdir != nil {
		f.MkdirMetadata = func(ctx context.Context, dir string,
			metadata fs.Metadata) (fs.Directory, error) {
			d, err := shieldedErr(s, func() (fs.Directory, error) {
				return mkdir(ctx, dir, metadata)
			})
			return s.wrapDir(d), err
		}
	}
}

// shieldWraps shields the functions of f about the notifications, the wrapping and the
// caches.
func (s *shield) shieldWraps(f *fs.Features) {
	if notify := f.ChangeNotify; notify != nil {
		f.ChangeNotify = func(ctx context.Context, fn func(string, fs.EntryType),
			interval <-chan time.Duration) {
			_ = s.try(func() error {
				notify(ctx, fn, interval)
				return nil
			})
		}
	}
	if unWrap := f.UnWrap; unWrap != nil {
		f.UnWrap = func() fs.Fs { return s.wrapFs(shielded(s, unWrap)) }
	}
	if wrapFs := f.WrapFs; wrapFs != nil {
		f.WrapFs = func() fs.Fs { return s.wrapFs(shielded(s, wrapFs)) }
	}
	if setWrapper := f.SetWrapper; setWrapper != nil {
		f.SetWrapper = func(w fs.Fs) {
			_ = s.try(func() error {
				setWrapper(w)
				return nil
			})
		}
	}
	if flush := f.DirCacheFlush; flush != nil {
		f.DirCacheFlush = func() {
			_ = s.try(func() error {
				flush()
				return nil
			})
		}
	}
}

// shieldPuts shields the functions of f that put objects and set directories.
func (s *shield) shieldPuts(f *fs.Features) {
	if link := f.PublicLink; link != nil {
		f.PublicLink = func(ctx context.Context, remote string, expire fs.Duration,
			unlink bool) (string, error) {
			return shieldedErr(s, func() (string, error) {
				return link(ctx, remote, expire, unlink)
			})
		}
	}
	// jscpd:ignore-start
	if put := f.PutUnchecked; put != nil {
		f.PutUnchecked = func(ctx context.Context, in io.Reader, src fs.ObjectInfo,
			options ...fs.OpenOption) (fs.Object, error) {
			o, err := shieldedErr(s, func() (fs.Object, error) {
				return put(ctx, in, unwrapInfo(src), options...)
			})
			return s.wrapObject(o), err
		}
	}
	if put := f.PutStream; put != nil {
		f.PutStream = func(ctx context.Context, in io.Reader, src fs.ObjectInfo,
			options ...fs.OpenOption) (fs.Object, error) {
			o, err := shieldedErr(s, func() (fs.Object, error) {
				return put(ctx, in, unwrapInfo(src), options...)
			})
			return s.wrapObject(o), err
		}
	}
	// jscpd:ignore-end
	if merge := f.MergeDirs; merge != nil {
		f.MergeDirs = func(ctx context.Context, dirs []fs.Directory) error {
			return s.try(func() error { return merge(ctx, unwrapDirs(dirs)) })
		}
	}
	if setModTime := f.DirSetModTime; setModTime != nil {
		f.DirSetModTime = func(ctx context.Context, dir string, modTime time.Time) error {
			return s.try(func() error { return setModTime(ctx, dir, modTime) })
		}
	}
}

// shieldListings shields the functions of f that list or clean the Fs; the callbacks get
// the entries shielded.
func (s *shield) shieldListings(f *fs.Features) {
	if cleanUp := f.CleanUp; cleanUp != nil {
		f.CleanUp = func(ctx context.Context) error {
			return s.try(func() error { return cleanUp(ctx) })
		}
	}
	if listR := f.ListR; listR != nil {
		f.ListR = func(ctx context.Context, dir string, callback fs.ListRCallback) error {
			return s.try(func() error {
				return listR(ctx, dir, s.wrapCallback(callback))
			})
		}
	}
	if listP := f.ListP; listP != nil {
		f.ListP = func(ctx context.Context, dir string, callback fs.ListRCallback) error {
			return s.try(func() error {
				return listP(ctx, dir, s.wrapCallback(callback))
			})
		}
	}
	if about := f.About; about != nil {
		f.About = func(ctx context.Context) (*fs.Usage, error) {
			return shieldedErr(s, func() (*fs.Usage, error) { return about(ctx) })
		}
	}
}

// shieldServices shields the writers, the information, the commands and the shutdown of
// f.
func (s *shield) shieldServices(f *fs.Features) {
	if open := f.OpenWriterAt; open != nil {
		f.OpenWriterAt = func(ctx context.Context, remote string,
			size int64) (fs.WriterAtCloser, error) {
			return shieldedErr(s, func() (fs.WriterAtCloser, error) {
				return open(ctx, remote, size)
			})
		}
	}
	if open := f.OpenChunkWriter; open != nil {
		f.OpenChunkWriter = func(ctx context.Context, remote string, src fs.ObjectInfo,
			options ...fs.OpenOption) (fs.ChunkWriterInfo, fs.ChunkWriter, error) {
			var (
				info   fs.ChunkWriterInfo
				writer fs.ChunkWriter
			)
			err := s.try(func() error {
				var err error
				info, writer, err = open(ctx, remote, unwrapInfo(src), options...)
				return err
			})
			return info, writer, err
		}
	}
	if userInfo := f.UserInfo; userInfo != nil {
		f.UserInfo = func(ctx context.Context) (map[string]string, error) {
			return shieldedErr(s, func() (map[string]string, error) {
				return userInfo(ctx)
			})
		}
	}
	if disconnect := f.Disconnect; disconnect != nil {
		f.Disconnect = func(ctx context.Context) error {
			return s.try(func() error { return disconnect(ctx) })
		}
	}
	if command := f.Command; command != nil {
		f.Command = func(ctx context.Context, name string, arg []string,
			opt map[string]string) (any, error) {
			return shieldedErr(s, func() (any, error) {
				return command(ctx, name, arg, opt)
			})
		}
	}
	if shutdown := f.Shutdown; shutdown != nil {
		f.Shutdown = func(ctx context.Context) error {
			return s.try(func() error { return shutdown(ctx) })
		}
	}
}

// caught keeps the first panic, stops the attempt and returns the error of the panic.
func (s *shield) caught(v any) error {
	err := panicError(v)
	root := s.root
	root.mu.Lock()
	if root.first == nil {
		root.first = err
	}
	root.mu.Unlock()
	s.stop()
	return err
}

// panicked returns the error of the first panic, nil without one.
func (s *shield) panicked() error {
	root := s.root
	root.mu.Lock()
	defer root.mu.Unlock()
	return root.first
}

// try returns the error of f or of its panic.
func (s *shield) try(f func() error) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = s.caught(v)
		}
	}()
	return f()
}

// shieldedErr returns the results of f or the zero value and the error of its panic.
func shieldedErr[T any](s *shield, f func() (T, error)) (T, error) {
	var v T
	err := s.try(func() error {
		var err error
		v, err = f()
		return err
	})
	return v, err
}

// shielded returns the result of f or the zero value after its panic.
func shielded[T any](s *shield, f func() T) (v T) {
	defer func() {
		if p := recover(); p != nil {
			_ = s.caught(p)
		}
	}()
	return f()
}

// wrapEntries replaces the objects and the directories of entries with their shields in
// place.
func (s *shield) wrapEntries(entries fs.DirEntries) fs.DirEntries {
	for i, e := range entries {
		switch e := e.(type) {
		case fs.Object:
			entries[i] = s.wrapObject(e)
		case fs.Directory:
			entries[i] = s.wrapDir(e)
		}
	}
	return entries
}

// wrapObject returns the shield of the object o, nil for nil.
func (s *shield) wrapObject(o fs.Object) fs.Object {
	if o == nil {
		return nil
	}
	return &shieldObject{Object: o, s: s}
}

// wrapDir returns the shield of the directory d, nil for nil.
func (s *shield) wrapDir(d fs.Directory) fs.Directory {
	if d == nil {
		return nil
	}
	return &shieldDir{Directory: d, s: s}
}

// unwrapObject returns the object that the shield o wraps, o itself when it is no shield:
// a backend gets its own objects, which it may require by type, for example in Copy.
func unwrapObject(o fs.Object) fs.Object {
	if so, ok := o.(*shieldObject); ok {
		return so.Object
	}
	return o
}

// unwrapInfo returns the object that the shield src wraps, src itself when it is no
// shield.
func unwrapInfo(src fs.ObjectInfo) fs.ObjectInfo {
	if so, ok := src.(*shieldObject); ok {
		return so.Object
	}
	return src
}

// unwrapFs returns the Fs that the shield f wraps, f itself when it is no shield.
func unwrapFs(f fs.Fs) fs.Fs {
	if sf, ok := f.(*shield); ok {
		return sf.Fs
	}
	return f
}

// unwrapDirs returns dirs with the directories that the shields wrap.
func unwrapDirs(dirs []fs.Directory) []fs.Directory {
	out := make([]fs.Directory, len(dirs))
	for i, d := range dirs {
		if sd, ok := d.(*shieldDir); ok {
			d = sd.Directory
		}
		out[i] = d
	}
	return out
}

// wrapCallback returns callback that gets the entries with the objects shielded.
func (s *shield) wrapCallback(callback fs.ListRCallback) fs.ListRCallback {
	return func(entries fs.DirEntries) error {
		return callback(s.wrapEntries(entries))
	}
}

// Name returns the name of the wrapped Fs.
func (s *shield) Name() string {
	return shielded(s, s.Fs.Name)
}

// Root returns the root of the wrapped Fs.
func (s *shield) Root() string {
	return shielded(s, s.Fs.Root)
}

// String returns the description of the wrapped Fs.
func (s *shield) String() string {
	return shielded(s, s.Fs.String)
}

// Precision returns the precision of the wrapped Fs.
func (s *shield) Precision() time.Duration {
	return shielded(s, s.Fs.Precision)
}

// Hashes returns the hashes of the wrapped Fs.
func (s *shield) Hashes() hash.Set {
	return shielded(s, s.Fs.Hashes)
}

// Features returns the features of the wrapped Fs with the shielded listings.
func (s *shield) Features() *fs.Features {
	return s.features
}

// List lists dir of the wrapped Fs with its objects shielded.
func (s *shield) List(ctx context.Context, dir string) (fs.DirEntries, error) {
	var entries fs.DirEntries
	err := s.try(func() error {
		var err error
		entries, err = s.Fs.List(ctx, dir)
		return err
	})
	return s.wrapEntries(entries), err
}

// NewObject returns the shielded object of the wrapped Fs.
func (s *shield) NewObject(ctx context.Context, remote string) (fs.Object, error) {
	var o fs.Object
	err := s.try(func() error {
		var err error
		o, err = s.Fs.NewObject(ctx, remote)
		return err
	})
	return s.wrapObject(o), err
}

// Put puts an object into the wrapped Fs.
func (s *shield) Put(ctx context.Context, in io.Reader, src fs.ObjectInfo,
	options ...fs.OpenOption) (fs.Object, error) {
	var o fs.Object
	err := s.try(func() error {
		var err error
		o, err = s.Fs.Put(ctx, in, unwrapInfo(src), options...)
		return err
	})
	return s.wrapObject(o), err
}

// Mkdir makes dir in the wrapped Fs.
func (s *shield) Mkdir(ctx context.Context, dir string) error {
	return s.try(func() error { return s.Fs.Mkdir(ctx, dir) })
}

// Rmdir removes dir of the wrapped Fs.
func (s *shield) Rmdir(ctx context.Context, dir string) error {
	return s.try(func() error { return s.Fs.Rmdir(ctx, dir) })
}

// shieldObject is an object of a shield.
type shieldObject struct {
	fs.Object
	s *shield
}

// Fs returns the shield.
func (o *shieldObject) Fs() fs.Info {
	return o.s
}

// String returns the description of the wrapped object.
func (o *shieldObject) String() string {
	return shielded(o.s, o.Object.String)
}

// Remote returns the path of the wrapped object.
func (o *shieldObject) Remote() string {
	return shielded(o.s, o.Object.Remote)
}

// ModTime returns the modification time of the wrapped object.
func (o *shieldObject) ModTime(ctx context.Context) time.Time {
	return shielded(o.s, func() time.Time { return o.Object.ModTime(ctx) })
}

// Size returns the size of the wrapped object.
func (o *shieldObject) Size() int64 {
	return shielded(o.s, o.Object.Size)
}

// Hash returns the hash of the wrapped object.
func (o *shieldObject) Hash(ctx context.Context, ty hash.Type) (string, error) {
	var sum string
	err := o.s.try(func() error {
		var err error
		sum, err = o.Object.Hash(ctx, ty)
		return err
	})
	return sum, err
}

// Storable reports whether the wrapped object can be stored.
func (o *shieldObject) Storable() bool {
	return shielded(o.s, o.Object.Storable)
}

// SetModTime sets the modification time of the wrapped object.
func (o *shieldObject) SetModTime(ctx context.Context, t time.Time) error {
	return o.s.try(func() error { return o.Object.SetModTime(ctx, t) })
}

// Open opens the wrapped object; its reader is shielded.
func (o *shieldObject) Open(ctx context.Context, options ...fs.OpenOption) (
	io.ReadCloser, error) {
	var rc io.ReadCloser
	err := o.s.try(func() error {
		var err error
		rc, err = o.Object.Open(ctx, options...)
		return err
	})
	if rc == nil {
		return nil, err
	}
	return &shieldReader{rc: rc, s: o.s}, err
}

// Update updates the wrapped object.
func (o *shieldObject) Update(ctx context.Context, in io.Reader, src fs.ObjectInfo,
	options ...fs.OpenOption) error {
	return o.s.try(func() error {
		return o.Object.Update(ctx, in, unwrapInfo(src), options...)
	})
}

// Remove removes the wrapped object.
func (o *shieldObject) Remove(ctx context.Context) error {
	return o.s.try(func() error { return o.Object.Remove(ctx) })
}

// MimeType returns the content type of the wrapped object, "" when it has none.
func (o *shieldObject) MimeType(ctx context.Context) string {
	do, ok := o.Object.(fs.MimeTyper)
	if !ok {
		return ""
	}
	return shielded(o.s, func() string { return do.MimeType(ctx) })
}

// ID returns the ID of the wrapped object, "" when it has none.
func (o *shieldObject) ID() string {
	do, ok := o.Object.(fs.IDer)
	if !ok {
		return ""
	}
	return shielded(o.s, do.ID)
}

// Metadata returns the metadata of the wrapped object, nil when it has none.
func (o *shieldObject) Metadata(ctx context.Context) (fs.Metadata, error) {
	var m fs.Metadata
	do, ok := o.Object.(fs.Metadataer)
	if !ok {
		return m, nil
	}
	err := o.s.try(func() error {
		var err error
		m, err = do.Metadata(ctx)
		return err
	})
	return m, err
}

// UnWrap returns the object that the wrapped object wraps, nil when it wraps none.
func (o *shieldObject) UnWrap() fs.Object {
	do, ok := o.Object.(fs.ObjectUnWrapper)
	if !ok {
		return nil
	}
	return o.s.wrapObject(shielded(o.s, do.UnWrap))
}

// GetTier returns the storage tier of the wrapped object, "" when it has none.
func (o *shieldObject) GetTier() string {
	do, ok := o.Object.(fs.GetTierer)
	if !ok {
		return ""
	}
	return shielded(o.s, do.GetTier)
}

// SetTier sets the storage tier of the wrapped object.
func (o *shieldObject) SetTier(tier string) error {
	do, ok := o.Object.(fs.SetTierer)
	if !ok {
		return fs.ErrorNotImplemented
	}
	return o.s.try(func() error { return do.SetTier(tier) })
}

// ParentID returns the ID of the parent of the wrapped object, "" when it has none.
func (o *shieldObject) ParentID() string {
	do, ok := o.Object.(fs.ParentIDer)
	if !ok {
		return ""
	}
	return shielded(o.s, do.ParentID)
}

// SetMetadata sets the metadata of the wrapped object.
func (o *shieldObject) SetMetadata(ctx context.Context, metadata fs.Metadata) error {
	do, ok := o.Object.(fs.SetMetadataer)
	if !ok {
		return fs.ErrorNotImplemented
	}
	return o.s.try(func() error { return do.SetMetadata(ctx, metadata) })
}

// shieldDir is a directory of a shield.
type shieldDir struct {
	fs.Directory
	s *shield
}

// Fs returns the shield.
func (d *shieldDir) Fs() fs.Info {
	return d.s
}

// String returns the description of the wrapped directory.
func (d *shieldDir) String() string {
	return shielded(d.s, d.Directory.String)
}

// Remote returns the path of the wrapped directory.
func (d *shieldDir) Remote() string {
	return shielded(d.s, d.Directory.Remote)
}

// ModTime returns the modification time of the wrapped directory.
func (d *shieldDir) ModTime(ctx context.Context) time.Time {
	return shielded(d.s, func() time.Time { return d.Directory.ModTime(ctx) })
}

// Size returns the size of the wrapped directory.
func (d *shieldDir) Size() int64 {
	return shielded(d.s, d.Directory.Size)
}

// Items returns the number of the items of the wrapped directory.
func (d *shieldDir) Items() int64 {
	return shielded(d.s, d.Directory.Items)
}

// ID returns the ID of the wrapped directory.
func (d *shieldDir) ID() string {
	return shielded(d.s, d.Directory.ID)
}

// Metadata returns the metadata of the wrapped directory, nil when it has none.
func (d *shieldDir) Metadata(ctx context.Context) (fs.Metadata, error) {
	var m fs.Metadata
	do, ok := d.Directory.(fs.Metadataer)
	if !ok {
		return m, nil
	}
	err := d.s.try(func() error {
		var err error
		m, err = do.Metadata(ctx)
		return err
	})
	return m, err
}

// SetMetadata sets the metadata of the wrapped directory.
func (d *shieldDir) SetMetadata(ctx context.Context, metadata fs.Metadata) error {
	do, ok := d.Directory.(fs.SetMetadataer)
	if !ok {
		return fs.ErrorNotImplemented
	}
	return d.s.try(func() error { return do.SetMetadata(ctx, metadata) })
}

// SetModTime sets the modification time of the wrapped directory.
func (d *shieldDir) SetModTime(ctx context.Context, t time.Time) error {
	do, ok := d.Directory.(fs.SetModTimer)
	if !ok {
		return fs.ErrorNotImplemented
	}
	return d.s.try(func() error { return do.SetModTime(ctx, t) })
}

// shieldReader is the reader of a shielded object.
type shieldReader struct {
	rc io.ReadCloser
	s  *shield
}

// Read reads the wrapped reader.
func (r *shieldReader) Read(p []byte) (int, error) {
	var n int
	err := r.s.try(func() error {
		var err error
		n, err = r.rc.Read(p)
		return err
	})
	return n, err
}

// Close closes the wrapped reader.
func (r *shieldReader) Close() error {
	return r.s.try(r.rc.Close)
}
