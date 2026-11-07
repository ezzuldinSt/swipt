package instproxy

import (
	"archive/zip"
	"io"
	"regexp"
	"strconv"

	E "github.com/sagernet/sing/common/exceptions"

	"howett.net/plist"
)

var (
	ErrNotPackage = E.New("instproxy: not an .ipa: no Payload/*.app/Info.plist")

	appInfo = regexp.MustCompile(`^Payload/[^/]+\.app/Info\.plist$`)
)

// PackageInfo is what an .ipa says about its app.
type PackageInfo struct {
	BundleID string
	Name     string
	Version  string
	Build    string
}

// ReadPackage reads the app's Info.plist out of an .ipa: a zip holding
// Payload/NAME.app.
func ReadPackage(archive io.ReaderAt, size int64) (PackageInfo, error) {
	reader, err := zip.NewReader(archive, size)
	if err != nil {
		return PackageInfo{}, E.Cause1(ErrNotPackage, err)
	}
	for _, file := range reader.File {
		if !appInfo.MatchString(file.Name) {
			continue
		}
		opened, err := file.Open()
		if err != nil {
			return PackageInfo{}, E.Cause(err, "instproxy: read ", file.Name)
		}
		data, err := io.ReadAll(opened)
		_ = opened.Close()
		if err != nil {
			return PackageInfo{}, E.Cause(err, "instproxy: read ", file.Name)
		}
		var fields struct {
			BundleID string `plist:"CFBundleIdentifier"`
			Name     string `plist:"CFBundleDisplayName"`
			BaseName string `plist:"CFBundleName"`
			Version  string `plist:"CFBundleShortVersionString"`
			Build    string `plist:"CFBundleVersion"`
		}
		if _, err = plist.Unmarshal(data, &fields); err != nil {
			return PackageInfo{}, E.Cause(err, "instproxy: decode ", file.Name)
		}
		if fields.BundleID == "" {
			return PackageInfo{}, E.New("instproxy: ", strconv.Quote(file.Name), " names no bundle")
		}
		name := fields.Name
		if name == "" {
			name = fields.BaseName
		}
		return PackageInfo{BundleID: fields.BundleID, Name: name, Version: fields.Version, Build: fields.Build}, nil
	}
	return PackageInfo{}, ErrNotPackage
}
