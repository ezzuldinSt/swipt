package device

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/afc"
	"github.com/swipt-automation/swipt/internal/coredevice/housearrest"
)

// A vended container stays open this long after its last request, so that a
// run of requests pays one vend.
const containerIdle = 30 * time.Second

// containerKey names a vend: the app, and whether only its Documents.
type containerKey struct {
	bundleID  string
	documents bool
}

// container keeps the AFC connection to one vend, used by one request at a
// time.
type container struct {
	turn chan struct{}

	access     sync.Mutex
	files      *afc.Client
	generation int
	closed     bool
}

type containers struct {
	access sync.Mutex
	open   map[containerKey]*container
	closed bool
}

func (c *containers) get(key containerKey) (*container, error) {
	c.access.Lock()
	defer c.access.Unlock()
	if c.closed {
		return nil, E.Cause(net.ErrClosed, "the device is disconnected")
	}
	it := c.open[key]
	if it == nil {
		it = &container{turn: make(chan struct{}, 1)}
		if c.open == nil {
			c.open = make(map[containerKey]*container)
		}
		c.open[key] = it
	}
	return it, nil
}

func (c *containers) close() {
	c.access.Lock()
	defer c.access.Unlock()
	c.closed = true
	for _, it := range c.open {
		it.close()
	}
}

func (k *container) close() {
	k.access.Lock()
	defer k.access.Unlock()
	k.closed = true
	k.generation++
	if k.files != nil {
		k.files.Close()
		k.files = nil
	}
}

// use runs fn on the vend's connection, opening one when there is none or the
// last ended, and closes it after containerIdle without another use.
func (k *container) use(ctx context.Context, open func(ctx context.Context) (*afc.Client, error), fn func(files *afc.Client) error) error {
	select {
	case k.turn <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-k.turn }()
	k.access.Lock()
	k.generation++
	files := k.files
	if files != nil && files.Err() != nil {
		files.Close()
		files, k.files = nil, nil
	}
	k.access.Unlock()
	if files == nil {
		var err error
		files, err = open(ctx)
		if err != nil {
			return err
		}
		k.access.Lock()
		if k.closed {
			k.access.Unlock()
			files.Close()
			return E.Cause(net.ErrClosed, "the device is disconnected")
		}
		k.files = files
		k.access.Unlock()
	}
	stop := context.AfterFunc(ctx, func() { files.Close() })
	err := fn(files)
	stop()
	k.access.Lock()
	defer k.access.Unlock()
	if files.Err() != nil || ctx.Err() != nil {
		files.Close()
		if k.files == files {
			k.files = nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	generation := k.generation
	time.AfterFunc(containerIdle, func() {
		k.access.Lock()
		defer k.access.Unlock()
		if k.generation == generation && k.files == files {
			files.Close()
			k.files = nil
		}
	})
	return err
}

func containerError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, housearrest.ErrNotInstalled), afc.IsNotFound(err):
		return E.Cause1(ErrNotFound, err)
	}
	return err
}

// Container runs use on the AFC connection to an app's container, or to its
// Documents directory alone, which the device vends through house_arrest. An
// app that is not installed, and a path that does not exist, are
// ErrNotFound.
func (p *Phone) Container(ctx context.Context, bundleID string, documents bool, use func(files *afc.Client) error) error {
	c, ctx, done, err := p.begin(ctx)
	if err != nil {
		return err
	}
	defer done()
	kept, err := c.containers.get(containerKey{bundleID, documents})
	if err != nil {
		return err
	}
	return containerError(kept.use(ctx, func(ctx context.Context) (*afc.Client, error) {
		return housearrest.Open(ctx, c.device, bundleID, documents)
	}, use))
}

// containerFile is a file open on a vend of its own, which closes with it.
type containerFile struct {
	*afc.File
	files *afc.Client
	done  func()
}

func (f *containerFile) Close() error {
	err := f.File.Close()
	f.files.Close()
	f.done()
	return err
}

// Finish closes the file; an aborted write removes what was written.
func (f *containerFile) Finish(abort error) error {
	err := f.File.Close()
	if abort != nil {
		_ = f.files.Remove(f.Path())
	}
	f.files.Close()
	f.done()
	return err
}

// OpenContainerFile opens a file in an app's container for reading on a vend
// of its own, so a long read holds up no other request.
func (p *Phone) OpenContainerFile(ctx context.Context, bundleID string, documents bool, path string) (io.ReadCloser, error) {
	return p.containerFile(ctx, bundleID, documents, func(files *afc.Client) (*afc.File, error) { return files.Open(path) })
}

// CreateContainerFile opens a file in an app's container for writing on a
// vend of its own.
func (p *Phone) CreateContainerFile(ctx context.Context, bundleID string, documents bool, path string) (*containerFile, error) {
	return p.containerFile(ctx, bundleID, documents, func(files *afc.Client) (*afc.File, error) { return files.Create(path) })
}

func (p *Phone) containerFile(ctx context.Context, bundleID string, documents bool, open func(files *afc.Client) (*afc.File, error)) (*containerFile, error) {
	c, ctx, done, err := p.begin(ctx)
	if err != nil {
		return nil, err
	}
	files, err := housearrest.Open(ctx, c.device, bundleID, documents)
	if err != nil {
		done()
		return nil, containerError(err)
	}
	file, err := open(files)
	if err != nil {
		files.Close()
		done()
		return nil, containerError(err)
	}
	return &containerFile{File: file, files: files, done: done}, nil
}
