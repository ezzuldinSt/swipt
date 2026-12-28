package memgraph

import (
	"fmt"
	"path"
	"strconv"
)

// Link is one end of a reference, as it is shown.
type Link struct {
	// Name is the class of the object at the end, or what else it is.
	Name string `json:"name"`
	// Address is the object's, empty for what is none.
	Address string `json:"address,omitempty"`
	// Place is the variable the reference stands in.
	Place  string `json:"place,omitempty"`
	Strong bool   `json:"strong,omitempty"`
	Size   uint64 `json:"size,omitempty"`
}

// Object is all about a block of the heap.
type Object struct {
	Name    string   `json:"name"`
	Address string   `json:"address"`
	Size    uint64   `json:"size"`
	Library string   `json:"library,omitempty"`
	Kinds   []string `json:"kinds,omitempty"`
	// Path leads to it from what is alive by itself, which comes first.
	Path []Link `json:"path"`
	Out  []Link `json:"out"`
	Into []Link `json:"into"`
	// OutCount and IntoCount count the references there are, of which some are told.
	OutCount  int `json:"outCount"`
	IntoCount int `json:"intoCount"`
}

// Describe tells all about a block, with at most some references each way.
func (g *Graph) Describe(index, most int) Object {
	node := g.Nodes[index]
	object := Object{Name: g.Name(index), Address: hex(node.Address), Size: node.Size, Path: []Link{}, Out: []Link{}, Into: []Link{}}
	if class := g.class(node.Class); class != nil {
		if class.Library != "" {
			object.Library = path.Base(class.Library)
		}
		for super := g.class(class.Super); super != nil && len(object.Kinds) < 16; super = g.class(super.Super) {
			object.Kinds = append(object.Kinds, super.Name)
		}
	}
	for _, reference := range g.Path(index) {
		object.Path = append(object.Path, g.linkFrom(reference))
	}
	out, into := g.Out(index), g.Into(index)
	object.OutCount, object.IntoCount = len(out), len(into)
	for _, reference := range out[:min(most, len(out))] {
		to := g.Nodes[reference.To]
		link := Link{Name: g.Name(reference.To), Place: g.placeOr(reference), Strong: reference.Strength == StrengthStrong, Size: to.Size}
		if to.Kind == KindBlock {
			link.Address = hex(to.Address)
		}
		object.Out = append(object.Out, link)
	}
	for _, reference := range into[:min(most, len(into))] {
		object.Into = append(object.Into, g.linkFrom(reference))
	}
	return object
}

// linkFrom tells the source of a reference.
func (g *Graph) linkFrom(reference Reference) Link {
	node := g.Nodes[reference.From]
	if node.Kind != KindBlock {
		return Link{Name: g.source(reference), Strong: true}
	}
	return Link{Name: g.Name(reference.From), Address: hex(node.Address), Place: g.placeOr(reference), Strong: reference.Strength == StrengthStrong, Size: node.Size}
}

func (g *Graph) placeOr(reference Reference) string {
	if place := g.Place(reference); place != "" {
		return place
	}
	return fmt.Sprintf("offset %d", reference.Offset)
}

func hex(address uint64) string {
	return "0x" + strconv.FormatUint(address, 16)
}

// LeakLine is a leak as it is shown in a list.
type LeakLine struct {
	Name    string `json:"name"`
	Address string `json:"address"`
	Cycle   bool   `json:"cycle,omitempty"`
	Count   int    `json:"count"`
	Bytes   uint64 `json:"bytes"`
}

// LeakLines are the leaks of a graph of leaks for a list.
func (g *Graph) LeakLines() []LeakLine {
	lines := []LeakLine{}
	for _, leak := range g.Leaks() {
		lines = append(lines, LeakLine{Name: g.Name(leak.Root), Address: hex(g.Nodes[leak.Root].Address), Cycle: leak.Cycle, Count: leak.Count, Bytes: leak.Bytes})
	}
	return lines
}
