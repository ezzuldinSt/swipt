package memgraph

import (
	"cmp"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Blocks counts the blocks of the heap, and their bytes.
func (g *Graph) Blocks() (count int, size uint64) {
	for _, node := range g.Nodes {
		if node.Kind == KindBlock && !node.dead {
			count++
			size += node.Size
		}
	}
	return count, size
}

// Name says what a node is: the class of the object in a block, or how large the block is
// when that is not known.
func (g *Graph) Name(index int) string {
	node := g.Nodes[index]
	switch node.Kind {
	case KindBlock:
		if class := g.class(node.Class); class != nil {
			return class.Name
		}
		return "malloc<" + strconv.FormatUint(node.Size, 10) + ">"
	case KindGlobals:
		return "global variables"
	case KindThread:
		if name := nameOf(g.threads, uint64(node.Class)); name != "" {
			return name
		}
		return "a thread"
	case KindRegion:
		if name := nameOf(g.threads, node.Address); name != "" {
			return "the stack of " + name
		}
		return "a region of memory"
	}
	return "the process"
}

func (g *Graph) class(index uint32) *Class {
	if index == 0 || uint64(index) >= uint64(len(g.Classes)) {
		return nil
	}
	return &g.Classes[index]
}

// Place names where in its source a reference stands: a variable of the object, by its name
// in the program, or a global variable's. It is empty when that is not known.
func (g *Graph) Place(reference Reference) string {
	node := g.Nodes[reference.From]
	if node.Kind != KindBlock {
		// Of a stack it is the function whose frame it is in.
		return nameOf(g.symbols, node.Address+reference.Offset)
	}
	// Each class names its own variables, and the superclass the rest.
	for index, depth := node.Class, 0; depth < 64; depth++ {
		class := g.class(index)
		if class == nil {
			return ""
		}
		if name := g.fieldAt(class.fields, reference.Offset, 0); name != "" {
			return name
		}
		index = class.Super
	}
	return ""
}

// fieldAt finds the variable at an offset, with the variable within it when it is a struct.
func (g *Graph) fieldAt(fields []uint32, offset uint64, depth int) string {
	const deepest = 6
	for _, index := range fields {
		if uint64(index) >= uint64(len(g.fields)) {
			continue
		}
		it := &g.fields[index]
		if offset < uint64(it.offset) || offset-uint64(it.offset) >= uint64(max(it.size, 1)) {
			continue
		}
		if depth < deepest {
			if within := g.fieldAt(it.fields, offset-uint64(it.offset), depth+1); within != "" {
				if it.name == "" {
					return within
				}
				return it.name + "." + within
			}
		}
		return it.name
	}
	return ""
}

// Stack names the thread on whose stack a reference stands, or is empty. A stack is among the
// globals of the graph, with a thread's name.
func (g *Graph) Stack(reference Reference) string {
	node := g.Nodes[reference.From]
	if node.Kind == KindBlock || node.Kind == KindThread {
		return ""
	}
	return nameOf(g.threads, node.Address+reference.Offset)
}

// Out are the references from a node, and Into the ones to it.
func (g *Graph) Out(index int) []Reference {
	return g.References[g.first[index]:g.first[index+1]]
}

func (g *Graph) Into(index int) []Reference {
	places := g.into[g.firstInto[index]:g.firstInto[index+1]]
	into := make([]Reference, len(places))
	for at, place := range places {
		into[at] = g.References[place]
	}
	return into
}

// Find answers the block of the heap an address is in.
func (g *Graph) Find(address uint64) (int, bool) {
	// Blocks are in the order of their addresses, after what is no memory.
	begin := slices.IndexFunc(g.Nodes, func(node Node) bool { return !node.dead && node.Address >= 1<<16 })
	if begin < 0 {
		return 0, false
	}
	nodes := g.Nodes[begin:]
	if g.sparse() {
		at := slices.IndexFunc(nodes, func(node Node) bool { return !node.dead && address-node.Address < max(node.Size, 1) })
		return begin + at, at >= 0
	}
	at := sort.Search(len(nodes), func(index int) bool { return nodes[index].Address > address }) - 1
	if at < 0 || address-nodes[at].Address >= max(nodes[at].Size, 1) {
		return 0, false
	}
	return begin + at, true
}

// sparse tells that some nodes are left out, as in a graph of leaks.
func (g *Graph) sparse() bool {
	return slices.ContainsFunc(g.Nodes, func(node Node) bool { return node.dead })
}

// ClassCount is how much of the heap the objects of a class take.
type ClassCount struct {
	Name    string `json:"name"`
	Library string `json:"library,omitempty"`
	Count   int    `json:"count"`
	Bytes   uint64 `json:"bytes"`
	// Own tells that the class is the app's, not the system's.
	Own bool `json:"own,omitempty"`
	// Object tells that it is a class of objects.
	Object bool `json:"object,omitempty"`
}

// Heap counts the heap by classes, the largest first; memory without a known class is
// counted as one by its size.
func (g *Graph) Heap() []ClassCount {
	counts := make(map[string]*ClassCount)
	for index, node := range g.Nodes {
		if node.Kind != KindBlock || node.dead {
			continue
		}
		name := g.Name(index)
		count := counts[name]
		if count == nil {
			count = &ClassCount{Name: name}
			if class := g.class(node.Class); class != nil {
				count.Library, count.Own, count.Object = path.Base(class.Library), IsOwn(class.Library), class.Object
				if class.Library == "" {
					count.Library = ""
				}
			}
			counts[name] = count
		}
		count.Count++
		count.Bytes += node.Size
	}
	heap := make([]ClassCount, 0, len(counts))
	for _, count := range counts {
		heap = append(heap, *count)
	}
	slices.SortFunc(heap, func(a, b ClassCount) int {
		return cmp.Or(cmp.Compare(b.Bytes, a.Bytes), strings.Compare(a.Name, b.Name))
	})
	return heap
}

// IsOwn tells whether a library is the app's: its executable, or one in its folder.
func IsOwn(library string) bool {
	return strings.Contains(library, ".app/") && !strings.HasPrefix(library, "/System/") && !strings.HasPrefix(library, "/Applications/")
}

// Instances are the blocks of a class, by the name Heap answers.
func (g *Graph) Instances(name string) []int {
	var found []int
	for index, node := range g.Nodes {
		if node.Kind == KindBlock && !node.dead && g.Name(index) == name {
			found = append(found, index)
		}
	}
	return found
}

// Path answers why a block is alive: the shortest way to it from what is alive by itself, a
// global variable or a thread's stack. What lasts is preferred to what holds it for the
// moment, a stack or a pool that is about to be emptied, and references that are known to
// keep an object to values that may be none. It is empty when nothing leads there.
func (g *Graph) Path(index int) []Reference {
	for _, how := range []struct{ strong, lasting bool }{{true, true}, {true, false}, {false, true}, {false, false}} {
		if found := g.path(index, how.strong, how.lasting); found != nil {
			return found
		}
	}
	return nil
}

// autoreleasePool is what the device calls a page of a pool.
const autoreleasePool = "@autoreleasepool content"

func (g *Graph) path(index int, strong, lasting bool) []Reference {
	// From the block to what refers to it, and so on, in the width.
	next := map[int]Reference{}
	seen := make([]bool, len(g.Nodes))
	seen[index] = true
	for queue := []int{index}; len(queue) > 0; queue = queue[1:] {
		for _, place := range g.into[g.firstInto[queue[0]]:g.firstInto[queue[0]+1]] {
			reference := g.References[place]
			root := g.Nodes[reference.From].Kind != KindBlock
			if seen[reference.From] || strong && !root && reference.Strength != StrengthStrong {
				continue
			}
			if lasting && (root && (g.Stack(reference) != "" || g.Nodes[reference.From].Kind == KindThread) || !root && g.Name(reference.From) == autoreleasePool) {
				continue
			}
			seen[reference.From] = true
			next[reference.From] = reference
			if root {
				way := []Reference{reference}
				for at := reference.To; at != index; at = next[at].To {
					way = append(way, next[at])
				}
				return way
			}
			queue = append(queue, reference.From)
		}
	}
	return nil
}

// Leak is memory that nothing alive refers to: a block and what only it leads to, or objects
// that keep each other.
type Leak struct {
	// Root is the block it is told by.
	Root int
	// Cycle tells that the root is kept by what it keeps itself.
	Cycle bool
	Count int
	Bytes uint64
	// Tree are the references that lead from the root to the others, each block once.
	Tree []Reference
}

// Leaks are the leaks of a graph that holds nothing else, the largest first.
func (g *Graph) Leaks() []Leak {
	var leaks []Leak
	taken := make([]bool, len(g.Nodes))
	take := func(root int, cycle bool) {
		leak := Leak{Root: root, Cycle: cycle}
		taken[root] = true
		for queue := []int{root}; len(queue) > 0; queue = queue[1:] {
			leak.Count++
			leak.Bytes += g.Nodes[queue[0]].Size
			for _, reference := range g.Out(queue[0]) {
				if !taken[reference.To] {
					taken[reference.To] = true
					leak.Tree = append(leak.Tree, reference)
					queue = append(queue, reference.To)
				}
			}
		}
		leaks = append(leaks, leak)
	}
	leaked := func(index int) bool { return g.Nodes[index].Kind == KindBlock && !g.Nodes[index].dead }
	// What no other leaked block refers to comes first; what is left is in cycles, or hangs
	// from one. A cycle is told by the block of it that leads to the most.
	for index := range g.Nodes {
		if leaked(index) && !slices.ContainsFunc(g.Into(index), func(reference Reference) bool { return reference.From != index }) {
			take(index, false)
		}
	}
	var left []int
	for index := range g.Nodes {
		if leaked(index) && !taken[index] {
			left = append(left, index)
		}
	}
	reaches := make(map[int]int, len(left))
	for _, index := range left {
		seen := map[int]bool{index: true}
		for queue := []int{index}; len(queue) > 0; queue = queue[1:] {
			for _, reference := range g.Out(queue[0]) {
				if !seen[reference.To] {
					seen[reference.To] = true
					queue = append(queue, reference.To)
				}
			}
		}
		reaches[index] = len(seen)
	}
	named := func(index int) int {
		if class := g.class(g.Nodes[index].Class); class != nil && class.Object {
			return 1
		}
		return 0
	}
	slices.SortStableFunc(left, func(a, b int) int {
		return cmp.Or(reaches[b]-reaches[a], named(b)-named(a), len(g.Into(b))-len(g.Into(a)))
	})
	for _, index := range left {
		if !taken[index] {
			take(index, true)
		}
	}
	slices.SortStableFunc(leaks, func(a, b Leak) int { return cmp.Compare(b.Bytes, a.Bytes) })
	return leaks
}
