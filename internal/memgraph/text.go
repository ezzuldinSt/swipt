package memgraph

import (
	"fmt"
	"path"
	"slices"
	"strings"
)

// Selection is what of the heap a report tells.
type Selection struct {
	// Name is a part of the classes' names, in any case; empty takes all.
	Name string
	// Own takes only the app's own classes.
	Own bool
	// Limit bounds the lines, unless it is 0.
	Limit int
}

func (s Selection) takes(count ClassCount) bool {
	return (!s.Own || count.Own) && (s.Name == "" || strings.Contains(strings.ToLower(count.Name), strings.ToLower(s.Name)))
}

// Title says of what process the graph is, and how much memory it uses.
func (g *Graph) Title() string {
	count, size := g.Blocks()
	title := fmt.Sprintf("%s [%d]: %d blocks, %s on the heap", g.Process, g.PID, count, bytesText(size))
	if g.Footprint > 0 {
		title += "; the footprint is " + bytesText(g.Footprint) + ", at its highest " + bytesText(g.Peak)
	}
	return title
}

// HeapText tells the heap by classes.
func (g *Graph) HeapText(selection Selection) string {
	var text strings.Builder
	text.WriteString(g.Title() + "\n")
	fmt.Fprintf(&text, "%8s %10s  %s\n", "count", "size", "class")
	left, leftBytes, lines := 0, uint64(0), 0
	for _, count := range g.Heap() {
		if !selection.takes(count) {
			continue
		}
		if selection.Limit > 0 && lines == selection.Limit {
			left++
			leftBytes += count.Bytes
			continue
		}
		lines++
		fmt.Fprintf(&text, "%8d %10s  %s", count.Count, bytesText(count.Bytes), short(count.Name))
		if count.Library != "" {
			text.WriteString("  (" + count.Library + ")")
		}
		text.WriteByte('\n')
	}
	switch {
	case lines == 0:
		text.WriteString("no class matches\n")
	case left > 0:
		fmt.Fprintf(&text, "… and %d more classes with %s; name a part of a class to see it\n", left, bytesText(leftBytes))
	}
	return strings.TrimRight(text.String(), "\n")
}

// InstancesText lists the objects of a class and what keeps each.
func (g *Graph) InstancesText(name string, limit int) string {
	found := g.Instances(name)
	var text strings.Builder
	fmt.Fprintf(&text, "%d of %s\n", len(found), short(name))
	for at, index := range found {
		if limit > 0 && at == limit {
			fmt.Fprintf(&text, "… and %d more\n", len(found)-limit)
			break
		}
		fmt.Fprintf(&text, "0x%x  %s", g.Nodes[index].Address, bytesText(g.Nodes[index].Size))
		// Who holds it tells objects of a class apart.
		for _, reference := range g.Into(index) {
			if reference.Strength == StrengthStrong {
				text.WriteString("  held by " + g.source(reference))
				break
			}
		}
		text.WriteByte('\n')
	}
	return strings.TrimRight(text.String(), "\n")
}

// source names what a reference comes from: the object with its variable, or the root.
func (g *Graph) source(reference Reference) string {
	node, place := g.Nodes[reference.From], g.Place(reference)
	if node.Kind == KindBlock {
		text := fmt.Sprintf("%s 0x%x", short(g.Name(reference.From)), node.Address)
		if place != "" {
			return text + " as " + place
		}
		return text + fmt.Sprintf(" at offset %d", reference.Offset)
	}
	if thread := g.Stack(reference); thread != "" {
		// The name goes on with the queue the thread serves.
		text := "the stack of " + strings.Join(strings.Fields(thread), " ")
		if place != "" {
			text += ", in " + place
		}
		return text
	}
	if node.Kind == KindGlobals && place != "" {
		return "the global variable " + place
	}
	if node.Kind == KindGlobals {
		return fmt.Sprintf("a global variable at 0x%x", node.Address+reference.Offset)
	}
	return g.Name(reference.From)
}

// ObjectText tells all about a block: what it is, what keeps it alive, what it refers to and
// what refers to it.
func (g *Graph) ObjectText(index, limit int) string {
	node := g.Nodes[index]
	var text strings.Builder
	fmt.Fprintf(&text, "%s 0x%x, %d bytes", g.Name(index), node.Address, node.Size)
	if class := g.class(node.Class); class != nil {
		var kinds []string
		for super := g.class(class.Super); super != nil && len(kinds) < 16; super = g.class(super.Super) {
			kinds = append(kinds, short(super.Name))
		}
		if len(kinds) > 0 {
			text.WriteString(", a " + strings.Join(kinds, ", "))
		}
		if class.Library != "" {
			text.WriteString("; from " + path.Base(class.Library))
		}
	}
	text.WriteString("\n\nkept alive by, from what is alive by itself:\n")
	way := g.Path(index)
	if len(way) == 0 {
		text.WriteString("  nothing: it is a leak, or was let go of as the graph was taken\n")
	}
	for step, reference := range way {
		text.WriteString("  " + strings.Repeat("  ", min(step, 20)) + g.source(reference))
		if reference.Strength != StrengthStrong && g.Nodes[reference.From].Kind == KindBlock {
			text.WriteString(" (it may be)")
		}
		text.WriteByte('\n')
	}
	list := func(title string, references []Reference, line func(Reference) string) {
		fmt.Fprintf(&text, "\n%s %d:\n", title, len(references))
		for at, reference := range references {
			if limit > 0 && at == limit {
				fmt.Fprintf(&text, "  … and %d more\n", len(references)-limit)
				break
			}
			text.WriteString("  " + line(reference))
			if reference.Strength != StrengthStrong {
				text.WriteString(" (it may be)")
			}
			text.WriteByte('\n')
		}
	}
	list("refers to", g.Out(index), func(reference Reference) string {
		return fmt.Sprintf("%s: %s 0x%x", g.placeOr(reference), short(g.Name(reference.To)), g.Nodes[reference.To].Address)
	})
	list("referred to by", g.Into(index), g.source)
	return strings.TrimRight(text.String(), "\n")
}

// LeaksText tells the leaks of a graph of leaks.
func (g *Graph) LeaksText(limit int) string {
	leaks := g.Leaks()
	count, size := g.Blocks()
	var text strings.Builder
	if count == 0 {
		return fmt.Sprintf("%s [%d]: no leaks", g.Process, g.PID)
	}
	fmt.Fprintf(&text, "%s [%d]: %d blocks leaked, %s, in %d leaks\n", g.Process, g.PID, count, bytesText(size), len(leaks))
	for at, leak := range leaks {
		if limit > 0 && at == limit {
			fmt.Fprintf(&text, "\n… and %d more leaks\n", len(leaks)-limit)
			break
		}
		kind := "leak"
		if leak.Cycle {
			kind = "cycle"
		}
		fmt.Fprintf(&text, "\n%s of %d blocks, %s: %s 0x%x\n", kind, leak.Count, bytesText(leak.Bytes), short(g.Name(leak.Root)), g.Nodes[leak.Root].Address)
		under := make(map[int][]Reference)
		for _, reference := range leak.Tree {
			under[reference.From] = append(under[reference.From], reference)
		}
		const treeLines = 12
		lines := 0
		var tell func(from, depth int)
		tell = func(from, depth int) {
			for _, reference := range under[from] {
				if lines++; lines > treeLines {
					return
				}
				fmt.Fprintf(&text, "  %s%s: %s 0x%x\n", strings.Repeat("  ", min(depth, 12)), g.placeOr(reference), short(g.Name(reference.To)), g.Nodes[reference.To].Address)
				tell(reference.To, depth+1)
			}
		}
		tell(leak.Root, 0)
		if len(leak.Tree) > treeLines {
			fmt.Fprintf(&text, "  … and %d more blocks\n", len(leak.Tree)-treeLines)
		}
		if leak.Cycle {
			for _, reference := range g.Into(leak.Root) {
				if slices.ContainsFunc(leak.Tree, func(in Reference) bool { return in.To == reference.From }) || reference.From == leak.Root {
					text.WriteString("  and back to it from " + g.source(reference) + "\n")
					break
				}
			}
		}
	}
	return strings.TrimRight(text.String(), "\n")
}

// short bounds a class's name: SwiftUI's can be thousands of characters long.
func short(name string) string {
	const most = 160
	if runes := []rune(name); len(runes) > most {
		return string(runes[:most]) + "…"
	}
	return name
}

func bytesText(size uint64) string {
	const unit = 1000
	if size < unit {
		return fmt.Sprintf("%d B", size)
	}
	value, name := float64(size)/unit, "kB"
	for _, next := range []string{"MB", "GB"} {
		if value < unit {
			break
		}
		value, name = value/unit, next
	}
	return fmt.Sprintf("%.1f %s", value, name)
}
