package debugserver

import (
	"context"
	"strings"
)

// Image is a binary loaded in the process: the executable, dyld or a library
// (jGetLoadedDynamicLibrariesInfos).
type Image struct {
	// LoadAddress is where the image's Mach-O header is in the process.
	LoadAddress uint64
	Path        string
	UUID        string
	Segments    []Segment
}

// Segment is one of an image's segments as its file names it: VMAddress is the address the
// file asks for, which the image's slide moves.
type Segment struct {
	Name      string
	VMAddress uint64
	VMSize    uint64
	FileOff   uint64
	FileSize  uint64
}

// Slide is how far the image is loaded from the addresses its file asks for: the load
// address less the __TEXT segment's.
func (i Image) Slide() uint64 {
	for _, segment := range i.Segments {
		if segment.Name == "__TEXT" {
			return i.LoadAddress - segment.VMAddress
		}
	}
	return 0
}

// Contains tells whether an address of the process is in one of the image's segments.
func (i Image) Contains(address uint64) bool {
	slide := i.Slide()
	for _, segment := range i.Segments {
		if segment.Name == "__PAGEZERO" {
			continue
		}
		start := segment.VMAddress + slide
		if address >= start && address < start+segment.VMSize {
			return true
		}
	}
	return false
}

// TextRange is the image's __TEXT segment in the process.
func (i Image) TextRange() (start, end uint64) {
	for _, segment := range i.Segments {
		if segment.Name == "__TEXT" {
			return i.LoadAddress, i.LoadAddress + segment.VMSize
		}
	}
	return i.LoadAddress, i.LoadAddress
}

// Name is the image's file name.
func (i Image) Name() string {
	return i.Path[strings.LastIndexByte(i.Path, '/')+1:]
}

type jsonImages struct {
	Images []struct {
		LoadAddress uint64 `json:"load_address"`
		Pathname    string `json:"pathname"`
		UUID        string `json:"uuid"`
		Segments    []struct {
			Name     string `json:"name"`
			VMAddr   uint64 `json:"vmaddr"`
			VMSize   uint64 `json:"vmsize"`
			FileOff  uint64 `json:"fileoff"`
			FileSize uint64 `json:"filesize"`
		} `json:"segments"`
	} `json:"images"`
}

// Images lists every image loaded in the stopped process.
func (c *Client) Images(ctx context.Context) ([]Image, error) {
	var raw jsonImages
	if err := c.requestJSON(ctx, `jGetLoadedDynamicLibrariesInfos:{"fetch_all_solibs":true}`, &raw); err != nil {
		return nil, err
	}
	return raw.images(), nil
}

func (raw *jsonImages) images() []Image {
	images := make([]Image, 0, len(raw.Images))
	for _, it := range raw.Images {
		image := Image{LoadAddress: it.LoadAddress, Path: it.Pathname, UUID: strings.ToUpper(it.UUID)}
		for _, segment := range it.Segments {
			image.Segments = append(image.Segments, Segment{Name: segment.Name, VMAddress: segment.VMAddr, VMSize: segment.VMSize, FileOff: segment.FileOff, FileSize: segment.FileSize})
		}
		images = append(images, image)
	}
	return images
}
