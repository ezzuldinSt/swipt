package automation

import (
	"context"
	"errors"
	"io"
	"path"
	"path/filepath"
	"regexp"
	"strconv"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/afc"
	"github.com/swipt-automation/swipt/internal/coredevice/housearrest"
	"github.com/swipt-automation/swipt/internal/device"
)

// The file roots that name an app's container on the device, and its
// Documents directory alone, followed by the bundle ID.
const (
	containerRoot = "app:"
	documentsRoot = "documents:"
)

var bundleIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// A containerStore is an app's container, or its Documents directory, on the
// device, reached through house_arrest.
type containerStore struct {
	ctx       context.Context
	phone     *device.Phone
	bundleID  string
	documents bool
	where     string
}

func (e *engine) containerStore(ctx context.Context, bundleID string, documents bool) (fileStore, error) {
	if !bundleIDPattern.MatchString(bundleID) {
		return nil, E.Cause1(ErrInvalid, E.New(strconv.Quote(bundleID), " is not a bundle ID"))
	}
	phone := e.host.options.Device
	if phone == nil {
		return nil, E.Cause1(device.ErrUnavailable, E.New("this server has no device"))
	}
	where := "the container of " + bundleID
	if documents {
		where = "the Documents of " + bundleID
	}
	return &containerStore{ctx: ctx, phone: phone, bundleID: bundleID, documents: documents, where: where}, nil
}

func (s *containerStore) Close() error {
	return nil
}

func (s *containerStore) describe() string {
	return s.where
}

// path is the name's path on the vend.
func (s *containerStore) path(name string) string {
	root := "/"
	if s.documents {
		root = housearrest.DocumentsRoot
	}
	if name == "." {
		return root
	}
	return path.Join(root, filepath.ToSlash(name))
}

func (s *containerStore) error(name string, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, housearrest.ErrNotInstalled):
		return E.Cause1(ErrNotFound, E.New("no app ", strconv.Quote(s.bundleID), " is installed"))
	case errors.Is(err, housearrest.ErrRefused):
		hint := "the device opens the whole container of an app it can debug, a development build; try its Documents, which an app with file sharing on allows"
		if s.documents {
			hint = "the device opens the Documents of an app with file sharing on, and the whole container of an app it can debug"
		}
		return E.Cause1(ErrNotAllowed, E.New("the device refused to open ", s.where, ": ", hint))
	case afc.IsNotFound(err):
		return FileNotFound(s.where, name)
	}
	if afcError, isAFC := errors.AsType[*afc.Error](err); isAFC {
		switch afcError.Code {
		case afc.CodePermDenied:
			return E.Cause1(ErrNotAllowed, E.New("the device does not allow access to ", strconv.Quote(filepath.ToSlash(name)), " in ", s.where))
		case afc.CodeObjectIsDir:
			return E.Cause1(ErrInvalid, E.New(strconv.Quote(filepath.ToSlash(name)), " in ", s.where, " is a directory"))
		}
	}
	return err
}

func (s *containerStore) use(name string, fn func(files *afc.Client) error) error {
	return s.error(name, s.phone.Container(s.ctx, s.bundleID, s.documents, fn))
}

func (s *containerStore) notRoot(name string) error {
	if name == "." {
		return E.Cause1(ErrInvalid, E.New("the path names ", s.where, " itself"))
	}
	return nil
}

func infoOf(name string, info afc.Info) FileInfo {
	return FileInfo{Name: name, Directory: info.Directory, Size: info.Size, Modified: info.Modified}
}

func (s *containerStore) stat(name string) (info FileInfo, found bool, err error) {
	err = s.use(name, func(files *afc.Client) error {
		stat, err := files.Stat(s.path(name))
		if afc.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		info, found = infoOf(path.Base(s.path(name)), stat), true
		return nil
	})
	return info, found, err
}

func (s *containerStore) list(name string) (entries []FileInfo, err error) {
	err = s.use(name, func(files *afc.Client) error {
		directory := s.path(name)
		names, err := files.ReadDirectory(directory)
		if err != nil {
			return err
		}
		entries = make([]FileInfo, 0, len(names))
		for _, entry := range names {
			// A file the device hides, such as the container manager's
			// metadata, is listed as a file.
			stat, _ := files.Stat(path.Join(directory, entry))
			entries = append(entries, infoOf(entry, stat))
		}
		return nil
	})
	return entries, err
}

func (s *containerStore) open(name string) (io.ReadCloser, error) {
	file, err := s.phone.OpenContainerFile(s.ctx, s.bundleID, s.documents, s.path(name))
	if err != nil {
		return nil, s.error(name, err)
	}
	return file, nil
}

func (s *containerStore) read(name string) (data []byte, err error) {
	err = s.use(name, func(files *afc.Client) error {
		data, err = files.ReadFile(s.path(name))
		return err
	})
	return data, err
}

func (s *containerStore) create(name string) (fileSink, error) {
	if err := s.notRoot(name); err != nil {
		return nil, err
	}
	file, err := s.phone.CreateContainerFile(s.ctx, s.bundleID, s.documents, s.path(name))
	if err != nil {
		return nil, s.error(name, err)
	}
	return file, nil
}

func (s *containerStore) write(name string, data []byte) error {
	if err := s.notRoot(name); err != nil {
		return err
	}
	return s.use(name, func(files *afc.Client) error {
		return files.WriteFile(s.path(name), data)
	})
}

func (s *containerStore) mkdir(name string) error {
	if err := s.notRoot(name); err != nil {
		return err
	}
	return s.use(name, func(files *afc.Client) error {
		return files.MakeDirectory(s.path(name))
	})
}

func (s *containerStore) remove(name string) error {
	if err := s.notRoot(name); err != nil {
		return err
	}
	return s.use(name, func(files *afc.Client) error {
		return files.RemoveAll(s.path(name))
	})
}

func (s *containerStore) copyTo(name string, destination fileStore, target string) error {
	return copyFiles(s, name, destination, target)
}

func (s *containerStore) moveTo(name string, destination fileStore, target string) error {
	if err := s.notRoot(name); err != nil {
		return err
	}
	if other, isContainer := destination.(*containerStore); isContainer && other.bundleID == s.bundleID && other.documents == s.documents {
		if err := other.notRoot(target); err != nil {
			return err
		}
		return s.use(name, func(files *afc.Client) error {
			return files.Rename(s.path(name), other.path(target))
		})
	}
	if err := copyFiles(s, name, destination, target); err != nil {
		return err
	}
	return s.remove(name)
}
