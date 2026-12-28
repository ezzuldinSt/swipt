package computer

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"io/fs"
	"math/big"
	"os"
	"path/filepath"

	E "github.com/sagernet/sing/common/exceptions"
)

const settingsFile = "server.json"

const (
	lowestPort  = 10000
	highestPort = 49151
)

type settings struct {
	Port int `json:"port"`
}

func loadSettings(directory string) (settings, error) {
	var loaded settings
	data, err := os.ReadFile(filepath.Join(directory, settingsFile))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return settings{}, err
	}
	if err == nil {
		if err = json.Unmarshal(data, &loaded); err != nil {
			// A file cut short by an earlier version's write kept the server from starting at
			// all. It is set aside, for whoever wants to know what port it named.
			path := filepath.Join(directory, settingsFile)
			if err = os.Rename(path, path+".damaged"); err != nil {
				return settings{}, E.Cause(err, "set the damaged ", settingsFile, " aside")
			}
			loaded = settings{}
		}
	}
	if loaded.Port >= lowestPort && loaded.Port <= highestPort {
		return loaded, nil
	}
	loaded.Port = randomPort()
	return loaded, loaded.save(directory)
}

// ServerPort is the port the server of this computer listens on, as it keeps it: for a
// program of ours that talks to it.
func ServerPort() (int, error) {
	directory, _, err := directories()
	if err != nil {
		return 0, err
	}
	data, err := os.ReadFile(filepath.Join(directory, settingsFile))
	if err != nil {
		return 0, E.Cause(err, "find the Swipt server of this computer; it has not run yet")
	}
	var stored settings
	if err = json.Unmarshal(data, &stored); err != nil {
		return 0, E.Cause(err, "read ", settingsFile)
	}
	return stored.Port, nil
}

func (s settings) save(directory string) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	// Written beside and moved into place: a write cut short, as by the power going, left a
	// file that does not parse, and the server refuses to start on one.
	path := filepath.Join(directory, settingsFile)
	temporary := path + ".new"
	if err = os.WriteFile(temporary, append(data, '\n'), 0o600); err != nil {
		return err
	}
	if err = os.Rename(temporary, path); err != nil {
		_ = os.Remove(temporary)
		return err
	}
	return nil
}

func randomPort() int {
	offset, _ := rand.Int(rand.Reader, big.NewInt(highestPort-lowestPort+1))
	return lowestPort + int(offset.Int64())
}
