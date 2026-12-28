// Package editors makes what an editor needs to debug through the Swipt server: a way to it
// for one that starts its debug adapter as a program, and an extension for Visual Studio Code.
package editors

import (
	"archive/zip"
	"bytes"
	"embed"
	"encoding/json"
	"encoding/xml"
	"io"
	"net"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
)

//go:embed vscode
var vscodeFiles embed.FS

// Bridge joins an editor that speaks to its debug adapter over the standard streams to the
// server at an address of this computer, until either is through.
func Bridge(address string, input io.Reader, output io.Writer) error {
	conn, err := net.Dial("tcp", address)
	if err != nil {
		return E.Cause(err, "connect to the Swipt server; is it running?")
	}
	defer conn.Close()
	go func() {
		_, _ = io.Copy(conn, input)
		// The editor is gone: the server ends the session it began.
		conn.Close()
	}()
	_, err = io.Copy(output, conn)
	if err != nil && strings.Contains(err.Error(), net.ErrClosed.Error()) {
		err = nil
	}
	return err
}

type vscodePackage struct {
	Name        string            `json:"name"`
	DisplayName string            `json:"displayName"`
	Description string            `json:"description"`
	Version     string            `json:"version"`
	Publisher   string            `json:"publisher"`
	Engines     map[string]string `json:"engines"`
}

// VSCodeExtension makes the extension as a .vsix file, which Visual Studio Code and the
// editors made from it install with `code --install-extension FILE`.
func VSCodeExtension() ([]byte, error) {
	manifest, err := vscodeFiles.ReadFile("vscode/package.json")
	if err != nil {
		return nil, err
	}
	var about vscodePackage
	if err = json.Unmarshal(manifest, &about); err != nil {
		return nil, err
	}
	escape := func(text string) string {
		var out strings.Builder
		_ = xml.EscapeText(&out, []byte(text))
		return out.String()
	}
	files := []struct{ name, text string }{
		{"[Content_Types].xml", `<?xml version="1.0" encoding="utf-8"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension=".json" ContentType="application/json"/><Default Extension=".vsixmanifest" ContentType="text/xml"/><Default Extension=".js" ContentType="application/javascript"/><Default Extension=".md" ContentType="text/markdown"/></Types>`},
		{"extension.vsixmanifest", `<?xml version="1.0" encoding="utf-8"?>
<PackageManifest Version="2.0.0" xmlns="http://schemas.microsoft.com/developer/vsx-schema/2011">
<Metadata>
<Identity Language="en-US" Id="` + escape(about.Name) + `" Version="` + escape(about.Version) + `" Publisher="` + escape(about.Publisher) + `"/>
<DisplayName>` + escape(about.DisplayName) + `</DisplayName>
<Description xml:space="preserve">` + escape(about.Description) + `</Description>
<Categories>Debuggers</Categories>
<Properties><Property Id="Microsoft.VisualStudio.Code.Engine" Value="` + escape(about.Engines["vscode"]) + `"/></Properties>
</Metadata>
<Installation><InstallationTarget Id="Microsoft.VisualStudio.Code"/></Installation>
<Dependencies/>
<Assets>
<Asset Type="Microsoft.VisualStudio.Code.Manifest" Path="extension/package.json" Addressable="true"/>
<Asset Type="Microsoft.VisualStudio.Services.Content.Details" Path="extension/README.md" Addressable="true"/>
</Assets>
</PackageManifest>`},
	}
	entries, err := vscodeFiles.ReadDir("vscode")
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		data, err := vscodeFiles.ReadFile("vscode/" + entry.Name())
		if err != nil {
			return nil, err
		}
		files = append(files, struct{ name, text string }{"extension/" + entry.Name(), string(data)})
	}
	var out bytes.Buffer
	archive := zip.NewWriter(&out)
	for _, file := range files {
		writer, err := archive.Create(file.name)
		if err != nil {
			return nil, err
		}
		if _, err = io.WriteString(writer, file.text); err != nil {
			return nil, err
		}
	}
	if err = archive.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
