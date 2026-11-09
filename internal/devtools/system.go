package devtools

import (
	"context"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/symbolfiles"
	"github.com/swipt-automation/swipt/internal/debugger"
)

// The debugger names the local symbols of the system's libraries by reading the device's
// symbols file in place, through the process it holds. A process whose sandbox keeps it
// from that file leaves them unnamed, and for that the whole file can be copied to this
// computer once, as a development environment does: a gigabyte, minutes over Wi-Fi.

// cacheIdentifierAt is where a cache file's header holds its identifier, 16 bytes.
const cacheIdentifierAt = 0x58

// FetchSystemSymbols copies the shared cache's symbols file from the device, reporting the
// bytes received of the total, and answers where it is kept. A file kept already for the
// device's cache is fetched again.
func (m *Manager) FetchSystemSymbols(ctx context.Context, progress func(received, total int64)) (string, error) {
	if m.SystemSymbols == "" {
		return "", E.New("the server keeps no symbols")
	}
	device, connection, release, err := m.host.UseDevice(ctx)
	if err != nil {
		return "", err
	}
	defer release()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(connection, cancel)()
	if !symbolfiles.Available(device) {
		return "", E.New("the device does not offer its shared cache's files")
	}
	// The file takes the tunnel for bulk data, so the device's other calls are not held up.
	bulk, done := device.Bulk(ctx, true)
	defer done()
	session, err := symbolfiles.Open(ctx, bulk)
	if err != nil {
		return "", err
	}
	defer session.Close()
	var wanted *symbolfiles.File
	for index := range session.Files {
		if session.Files[index].Symbols() {
			wanted = &session.Files[index]
			break
		}
	}
	if wanted == nil {
		return "", E.New("the device's shared cache has no symbols file")
	}
	folder := filepath.Dir(debugger.CacheSymbolsPath(m.SystemSymbols, ""))
	if err = os.MkdirAll(folder, 0o755); err != nil {
		return "", err
	}
	partial := filepath.Join(folder, "fetching.partial")
	out, err := os.Create(partial)
	if err != nil {
		return "", err
	}
	err = session.Fetch(ctx, *wanted, out, func(received int64) {
		if progress != nil {
			progress(received, wanted.Size)
		}
	})
	identifier := make([]byte, 16)
	if err == nil {
		_, err = out.ReadAt(identifier, cacheIdentifierAt)
	}
	err = E.Errors(err, out.Close())
	if err != nil {
		os.Remove(partial)
		return "", err
	}
	path := debugger.CacheSymbolsPath(m.SystemSymbols, strings.ToUpper(hex.EncodeToString(identifier)))
	if err = os.Rename(partial, path); err != nil {
		os.Remove(partial)
		return "", err
	}
	return path, nil
}
