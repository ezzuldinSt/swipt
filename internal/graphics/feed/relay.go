package feed

import (
	"strconv"
	"strings"
)

// RelayState is what Relay.Push made of a unit.
type RelayState int

const (
	// RelaySample is a sample to pass on.
	RelaySample RelayState = iota
	// RelayWaiting is a unit dropped while the relay waits for a keyframe: the first, or the
	// next after a damaged unit. The caller asks the device for one.
	RelayWaiting
	// RelayTiled is a unit of a tiled stream, whose bands the relay does not compose.
	RelayTiled
)

// Relay passes the stream's access units on as Annex B samples to a decoder elsewhere, such as
// a browser's, without decoding them: it starts at a keyframe, gives a keyframe that comes
// without parameter sets the last ones, and after a damaged unit waits for the next keyframe.
// One goroutine uses it, such as the feed's unit listener.
type Relay struct {
	sets    *parameterSets
	codec   string
	started bool
}

// RelayedSample is an access unit as an Annex B byte stream.
type RelayedSample struct {
	Data []byte
	Key  bool
	// Codec is the codec string of the stream's parameter sets (ISO/IEC 14496-15 E.3), and
	// Width and Height its luma size less the conformance window.
	Codec         string
	Width, Height int
	// Turns is the quarter turns clockwise that make the picture upright.
	Turns int
}

// Restart makes the relay wait for the next keyframe, as after a sample the caller dropped.
func (r *Relay) Restart() {
	r.started = false
}

// Push answers the unit as a sample written over buffer, or why it is not passed on.
func (r *Relay) Push(buffer []byte, unit *AccessUnit) (RelayedSample, RelayState) {
	if unit.Bands > 1 {
		return RelayedSample{}, RelayTiled
	}
	if unit.Damaged {
		r.started = false
		return RelayedSample{}, RelayWaiting
	}
	key := unit.IsKeyframe()
	if key && unit.HasParameterSets() {
		if sets, ok := readParameterSets(unit.NALs); ok && !sets.equal(r.sets) {
			codec, ok := hevcCodec(sets.sps)
			if !ok {
				return RelayedSample{}, RelayWaiting
			}
			r.sets, r.codec = sets, codec
		}
	}
	if !r.started {
		if !key || r.sets == nil {
			return RelayedSample{}, RelayWaiting
		}
		r.started = true
	}
	return RelayedSample{
		Data: annexB(buffer, unit, r.sets), Key: key, Codec: r.codec,
		Width: r.sets.width, Height: r.sets.height, Turns: unit.Turns(),
	}, RelaySample
}

// hevcCodec answers the codec string of an SPS for a byte stream with its parameter sets in
// band, "hev1" (ISO/IEC 14496-15 E.3): the general profile space, profile, compatibility flags
// in reverse bit order, tier and level, and the constraint flags' six bytes less the trailing
// zero ones.
func hevcCodec(sps []byte) (string, bool) {
	if len(sps) < 15 || NALType(sps) != nalSPS {
		return "", false
	}
	r := &bitReader{data: unescaped(sps[2:])}
	if len(r.data) < 13 {
		return "", false
	}
	r.skip(4) // sps_video_parameter_set_id
	r.skip(3) // sps_max_sub_layers_minus1
	r.skip(1) // sps_temporal_id_nesting_flag
	space := r.bits(2)
	tier := r.bits(1)
	profile := r.bits(5)
	var compatibility uint32
	for flag := range 32 {
		compatibility |= r.bit() << flag
	}
	var constraints [6]byte
	for index := range constraints {
		constraints[index] = byte(r.bits(8))
	}
	level := r.bits(8)
	var codec strings.Builder
	codec.WriteString("hev1.")
	if space > 0 {
		codec.WriteByte(byte('A' + space - 1))
	}
	codec.WriteString(strconv.Itoa(int(profile)))
	codec.WriteString("." + strconv.FormatUint(uint64(compatibility), 16) + ".")
	if tier == 1 {
		codec.WriteByte('H')
	} else {
		codec.WriteByte('L')
	}
	codec.WriteString(strconv.Itoa(int(level)))
	last := len(constraints)
	for last > 0 && constraints[last-1] == 0 {
		last--
	}
	for _, value := range constraints[:last] {
		codec.WriteString("." + strings.ToUpper(strconv.FormatUint(uint64(value), 16)))
	}
	return codec.String(), true
}
