package gputrace

import (
	"cmp"
	"math"
	"slices"
)

// A patch is a triangle or a square that the GPU divides into triangles, and the vertex function
// makes a vertex of each of their corners. The engine tells the corners, with where in the patch
// they are, but not which three belong together. The GPU goes by what Direct3D 11's reference
// tessellator does, so that follows from where they are: the points lie on rings, one inside of the
// other, and the sides of two rings are joined by a rule that knows only how many points they have.

// patchPoint is a point of a patch that some of the vertices are at: how much of each corner of a
// triangle there is, or the two coordinates of a square.
type patchPoint struct {
	at       [3]float64
	vertices []int
}

const (
	// patchEdge is how near to an edge of the patch the points on it are, and patchRing how near to
	// each other the parts are that points on a ring have in common.
	patchEdge = 1e-7
	patchRing = 4e-5
)

// patchTurns is the order in which the GPU puts points on half an edge as its number of parts grows,
// and joins those of two edges.
var patchTurns = [33]int{0, 32, 16, 8, 17, 4, 18, 9, 19, 2, 20, 10, 21, 5, 22, 11, 23, 1, 24, 12, 25, 6, 26, 13, 27, 3, 28, 14, 29, 7, 30, 15, 31}

// patchSteps tells how the side of a ring, of so many parts, is joined to the same side of the ring
// inside of it: for each triangle whether it has a part of the outer side, or else one of the inner.
func patchSteps(outer, inner int) []bool {
	half := func(parts int) int {
		if parts%2 == 1 {
			return (parts - 1) / 2
		}
		return parts / 2
	}
	// The ring outside of the inner one has two parts more.
	outside, inside := half(outer), half(inner+2)
	steps := make([]bool, 0, outer+inner)
	if outside > 0 {
		steps = append(steps, true)
	}
	for _, turn := range patchTurns[1:] {
		if turn < inside {
			steps = append(steps, false)
		}
		if turn < outside {
			steps = append(steps, true)
		}
	}
	if inner%2 == 1 {
		steps = append(steps, false)
	}
	if outer%2 == 1 {
		steps = append(steps, true)
	}
	for _, turn := range slices.Backward(patchTurns[1:]) {
		if turn < outside {
			steps = append(steps, true)
		}
		if turn < inside {
			steps = append(steps, false)
		}
	}
	if outside > 0 {
		steps = append(steps, true)
	}
	return steps
}

// patchSides are the points on the sides of a ring, each side with both of its corners, one after
// another counterclockwise as the first two coordinates go to the right and up.
type patchSides [][]int

// patchTriangles joins the points of a patch, counterclockwise. It answers false when that is not
// what the GPU made of them, as each point then belongs to other than as many triangles as it is
// told vertices of.
func patchTriangles(square bool, points []patchPoint) ([][3]int, bool) {
	if len(points) == 0 {
		return nil, false
	}
	var rings []patchSides
	left := make([]int, len(points))
	for index := range left {
		left[index] = index
	}
	for edge := patchEdge; len(left) > 0; edge = patchRing {
		ring, rest, found := patchRingOf(square, points, left, edge)
		if !found {
			return nil, false
		}
		rings, left = append(rings, ring), rest
	}
	if triangles, right := patchJoin(square, points, rings); right || len(rings) > 1 {
		return triangles, right
	}
	// A factor of 1 for the inside is taken as a little more where parts of a factor count. Then
	// there is a second ring that lies on the first.
	for _, flat := range patchFlat(square, points, rings[0]) {
		if triangles, right := patchJoin(square, points, flat); right {
			return triangles, true
		}
	}
	return nil, false
}

// patchFlat answers what two rings a single one may be: the second has the corners only, or where
// one coordinate has parts inside also the points that two sides across from each other share.
func patchFlat(square bool, points []patchPoint, whole patchSides) [][]patchSides {
	inside := make(patchSides, len(whole))
	for index, side := range whole {
		inside[index] = []int{side[0], side[len(side)-1]}
	}
	ways := [][]patchSides{{whole, inside}}
	if !square {
		return ways
	}
	for first := range 2 {
		// The two sides that go along the same coordinate, the second of them backwards.
		one, other, along := whole[first], slices.Clone(whole[first+2]), first
		slices.Reverse(other)
		var shared [2][]int
		for _, a := range one[1:max(len(one)-1, 1)] {
			for _, b := range other[1:max(len(other)-1, 1)] {
				if points[a].at[along] == points[b].at[along] {
					shared[0], shared[1] = append(shared[0], a), append(shared[1], b)
				}
			}
		}
		if len(shared[0]) == 0 {
			continue
		}
		slices.Reverse(shared[1])
		inner := make(patchSides, 4)
		for index, own := range shared {
			inner[first+2*index] = own
			inner[(first+2*index+1)%4] = []int{own[len(own)-1], shared[1-index][0]}
		}
		// A side of the first ring may have the same points, or others.
		for others := range 4 {
			outer := slices.Clone(whole)
			for index, own := range shared {
				if others&(1<<index) == 0 {
					outer[first+2*index] = slices.DeleteFunc(slices.Clone(whole[first+2*index]), func(point int) bool { return slices.Contains(own, point) })
				}
			}
			ways = append(ways, []patchSides{outer, inner})
		}
	}
	return ways
}

// patchJoin joins rings, each to the one inside of it, and says whether that is right.
func patchJoin(square bool, points []patchPoint, rings []patchSides) ([][3]int, bool) {
	var triangles [][3]int
	for index := range rings[1:] {
		for side, outer := range rings[index] {
			triangles = append(triangles, patchJoined(outer, rings[index+1][side])...)
		}
	}
	// What the last ring has inside of it, if it is not a point or a line.
	outer := rings[len(rings)-1]
	switch parts := func(side int) int { return len(outer[side]) - 1 }; {
	case !square && parts(0) == 1 && parts(1) == 1:
		triangles = append(triangles, [3]int{outer[0][0], outer[0][1], outer[1][1]})
	case square && parts(0) > 0 && parts(1) == 1:
		// One row of squares, from left to right.
		below, above := outer[0], slices.Clone(outer[2])
		slices.Reverse(above)
		if len(above) != len(below) {
			return nil, false
		}
		for at := range parts(0) {
			triangles = append(triangles, [3]int{below[at], below[at+1], above[at]}, [3]int{below[at+1], above[at+1], above[at]})
		}
	case square && parts(0) == 1:
		// One from below up, where the middle one is divided the other way.
		first, second := slices.Clone(outer[3]), outer[1]
		slices.Reverse(first)
		if len(first) != len(second) {
			return nil, false
		}
		for at := range parts(1) {
			if parts(1)%2 == 1 && at == parts(1)/2 {
				triangles = append(triangles, [3]int{first[at], second[at], first[at+1]}, [3]int{second[at], second[at+1], first[at+1]})
			} else {
				triangles = append(triangles, [3]int{first[at], second[at], second[at+1]}, [3]int{first[at], second[at+1], first[at+1]})
			}
		}
	}
	told := make([]int, len(points))
	for _, triangle := range triangles {
		for _, point := range triangle {
			told[point]++
		}
	}
	for index, point := range points {
		if told[index] != len(point.vertices) {
			return nil, false
		}
	}
	return triangles, true
}

// patchJoined are the triangles between two sides.
func patchJoined(outer, inner []int) [][3]int {
	steps := patchSteps(len(outer)-1, len(inner)-1)
	triangles := make([][3]int, 0, len(steps))
	out, in := 0, 0
	for _, outside := range steps {
		if outside {
			triangles = append(triangles, [3]int{outer[out], outer[out+1], inner[in]})
			out++
		} else {
			triangles = append(triangles, [3]int{outer[out], inner[in+1], inner[in]})
			in++
		}
	}
	return triangles
}

// patchRingOf answers the outermost ring of points, and what is left inside of it.
func patchRingOf(square bool, points []patchPoint, left []int, edge float64) (sides patchSides, rest []int, found bool) {
	least, most := [3]float64{math.Inf(1), math.Inf(1), math.Inf(1)}, [3]float64{math.Inf(-1), math.Inf(-1), math.Inf(-1)}
	for _, index := range left {
		for part, value := range points[index].at {
			least[part], most[part] = min(least[part], value), max(most[part], value)
		}
	}
	// A side is the points at one end of a coordinate, by another one.
	type sideOf struct {
		part, by   int
		high, down bool
	}
	ways := []sideOf{{part: 0, by: 2}, {part: 1, by: 0}, {part: 2, by: 1}}
	if square {
		ways = []sideOf{{part: 1, by: 0}, {part: 0, by: 1, high: true}, {part: 1, by: 0, high: true, down: true}, {part: 0, by: 1, down: true}}
	}
	on := func(index int, way sideOf) bool {
		if way.high {
			return points[index].at[way.part] >= most[way.part]-edge
		}
		return points[index].at[way.part] <= least[way.part]+edge
	}
	for _, way := range ways {
		var side []int
		for _, index := range left {
			if on(index, way) {
				side = append(side, index)
			}
		}
		slices.SortFunc(side, func(a, b int) int {
			order := cmp.Compare(points[a].at[way.by], points[b].at[way.by])
			if way.down {
				order = -order
			}
			return order
		})
		if len(side) == 0 {
			return nil, nil, false
		}
		sides = append(sides, side)
	}
	// Each side begins where the one before it ends.
	for index, side := range sides {
		if before := sides[(index+len(sides)-1)%len(sides)]; before[len(before)-1] != side[0] {
			return nil, nil, false
		}
	}
	for _, index := range left {
		if !slices.ContainsFunc(ways, func(way sideOf) bool { return on(index, way) }) {
			rest = append(rest, index)
		}
	}
	return sides, rest, true
}
