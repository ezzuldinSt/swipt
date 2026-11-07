package automation

import (
	"context"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/sagernet/sing/common"
	"github.com/swipt-automation/swipt/internal/jsc"
)

func (e *engine) fileRoot(ctx context.Context, kind string) (fileStore, error) {
	if bundleID, isApp := strings.CutPrefix(kind, containerRoot); isApp {
		return e.containerStore(ctx, bundleID, false)
	}
	if bundleID, isApp := strings.CutPrefix(kind, documentsRoot); isApp {
		return e.containerStore(ctx, bundleID, true)
	}
	if kind == "cache" && e.caches != "" {
		if err := os.MkdirAll(e.caches, 0o755); err != nil {
			return nil, err
		}
		return openFileRoot(e.caches, "the cache directory")
	}
	return swipletRoot(e.swiplet, kind)
}

type fileLocation struct {
	root fileStore
	name string
}

func (e *engine) fileLocation(ctx context.Context, kind, name string) (*fileLocation, error) {
	cleaned, err := cleanName(name)
	if err != nil {
		return nil, err
	}
	root, err := e.fileRoot(ctx, kind)
	if err != nil {
		return nil, err
	}
	return &fileLocation{root: root, name: cleaned}, nil
}

func (o *operation) oneFileLocation(ctx context.Context) (*fileLocation, error) {
	var kind, name string
	if err := o.decode(2, &kind, &name); err != nil {
		return nil, err
	}
	return o.engine.fileLocation(ctx, kind, name)
}

type fileStat struct {
	Kind     string `json:"kind"`
	Size     int64  `json:"size"`
	Modified int64  `json:"modified"`
}

type fileEntry struct {
	Name      string `json:"name"`
	Directory bool   `json:"directory"`
}

func fsStat(ctx context.Context, call *operation) (any, error) {
	at, err := call.oneFileLocation(ctx)
	if err != nil {
		return nil, err
	}
	defer at.root.Close()
	info, found, err := at.root.stat(at.name)
	if err != nil || !found {
		return nil, err
	}
	kind := "file"
	if info.Directory {
		kind = "directory"
	}
	return fileStat{Kind: kind, Size: info.Size, Modified: info.Modified.UnixMilli()}, nil
}

func fsList(ctx context.Context, call *operation) (any, error) {
	at, err := call.oneFileLocation(ctx)
	if err != nil {
		return nil, err
	}
	defer at.root.Close()
	files, err := at.root.list(at.name)
	if err != nil {
		return nil, err
	}
	return common.Map(files, func(file FileInfo) fileEntry { return fileEntry{Name: file.Name, Directory: file.Directory} }), nil
}

func fsRead(ctx context.Context, call *operation) (any, error) {
	at, err := call.oneFileLocation(ctx)
	if err != nil {
		return nil, err
	}
	defer at.root.Close()
	data, err := at.root.read(at.name)
	if err != nil {
		return nil, err
	}
	return jsc.Bytes(data), nil
}

func fsWrite(ctx context.Context, call *operation) (any, error) {
	var kind, name, key string
	if err := call.decode(3, &kind, &name, &key); err != nil {
		return nil, err
	}
	at, err := call.engine.fileLocation(ctx, kind, name)
	if err != nil {
		return nil, err
	}
	defer at.root.Close()
	data, err := call.engine.takeBlob(key)
	if err != nil {
		return nil, err
	}
	return nil, at.root.write(at.name, data)
}

func fsWriter(ctx context.Context, call *operation) (any, error) {
	at, err := call.oneFileLocation(ctx)
	if err != nil {
		return nil, err
	}
	defer at.root.Close()
	file, err := at.root.create(at.name)
	if err != nil {
		return nil, err
	}
	return call.engine.addResource(&resource{writer: file, finish: file.Finish}), nil
}

type fileSource struct {
	access sync.Mutex
	open   func() (io.ReadCloser, error)
	file   io.ReadCloser
	closed bool
}

func (s *fileSource) opened() (io.ReadCloser, error) {
	s.access.Lock()
	defer s.access.Unlock()
	if s.closed {
		return nil, os.ErrClosed
	}
	if s.file == nil {
		file, err := s.open()
		if err != nil {
			return nil, err
		}
		s.file = file
	}
	return s.file, nil
}

func (s *fileSource) Read(buffer []byte) (int, error) {
	file, err := s.opened()
	if err != nil {
		return 0, err
	}
	return file.Read(buffer)
}

func (s *fileSource) Close() error {
	s.access.Lock()
	defer s.access.Unlock()
	s.closed = true
	if s.file == nil {
		return nil
	}
	return s.file.Close()
}

func (e *engine) openFile(arguments []jsc.Value) (any, error) {
	values, err := texts(arguments, 2)
	if err != nil {
		return nil, err
	}
	return e.newFileSource(values[0], values[1]), nil
}

func (e *engine) newFileSource(kind, name string) string {
	source := &fileSource{open: func() (io.ReadCloser, error) {
		at, err := e.fileLocation(context.Background(), kind, name)
		if err != nil {
			return nil, err
		}
		defer at.root.Close()
		return at.root.open(at.name)
	}}
	return e.addResource(&resource{reader: source, finish: func(error) error { return source.Close() }})
}

func fsMkdir(ctx context.Context, call *operation) (any, error) {
	at, err := call.oneFileLocation(ctx)
	if err != nil {
		return nil, err
	}
	defer at.root.Close()
	return nil, at.root.mkdir(at.name)
}

func fsRemove(ctx context.Context, call *operation) (any, error) {
	at, err := call.oneFileLocation(ctx)
	if err != nil {
		return nil, err
	}
	defer at.root.Close()
	return nil, at.root.remove(at.name)
}

func fsTransfer(move bool) operationFunc {
	return func(ctx context.Context, call *operation) (any, error) {
		var fromKind, fromName, toKind, toName string
		if err := call.decode(4, &fromKind, &fromName, &toKind, &toName); err != nil {
			return nil, err
		}
		from, err := call.engine.fileLocation(ctx, fromKind, fromName)
		if err != nil {
			return nil, err
		}
		defer from.root.Close()
		to, err := call.engine.fileLocation(ctx, toKind, toName)
		if err != nil {
			return nil, err
		}
		defer to.root.Close()
		if move {
			return nil, from.root.moveTo(from.name, to.root, to.name)
		}
		return nil, from.root.copyTo(from.name, to.root, to.name)
	}
}
