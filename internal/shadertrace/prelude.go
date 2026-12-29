package shadertrace

import "strings"

// prelude is what the notes call. Each writes into a buffer behind those before it: what it tells
// with the note's number and, of a value, a number for its type and how many parts follow, the way
// to the part of it, and the bits. A vector is one of them, a matrix one for each column. Where the
// buffer is the device's side puts in. Its first 32 bytes are for the count, for which of the
// shader's runs is to tell, and for how many there were: runs for the same pixel go on at the same
// time, so that only one tells at a time. The threads that only help a pixel with its neighbors write nothing, as the GPU has it.
// A loop asks whether the room is full and ends then: the GPU gives up a shader that takes it long.
var prelude = strings.NewReplacer("    ", "").Replace(`#include <metal_stdlib>
inline void swiptNote(uint what, uint mark, ulong path, uint4 bits) {
    uint at = metal::atomic_fetch_add_explicit(reinterpret_cast<device metal::atomic_uint *>(SWIPT_ADDRESS), 1u, metal::memory_order_relaxed);
    if (at >= SWIPT_MOST) return;
    device uint4 *note = reinterpret_cast<device uint4 *>(SWIPT_ADDRESS + 32) + at * 2;
    note[0] = uint4(what, mark, uint(path), uint(path >> 32));
    note[1] = bits;
}
inline bool swiptOther() {
    device metal::atomic_uint *room = reinterpret_cast<device metal::atomic_uint *>(SWIPT_ADDRESS);
    return metal::atomic_fetch_add_explicit(room + 2, 1u, metal::memory_order_relaxed) != metal::atomic_load_explicit(room + 1, metal::memory_order_relaxed);
}
#if __METAL_VERSION__ >= 230
#define SWIPT_HELPS metal::simd_is_helper_thread()
#else
#define SWIPT_HELPS false
#endif
inline bool swiptFull() { return metal::atomic_load_explicit(reinterpret_cast<device metal::atomic_uint *>(SWIPT_ADDRESS), metal::memory_order_relaxed) >= SWIPT_MOST; }
inline void swiptEnter(uint id) { swiptNote(id, 0, 0, uint4(0)); }
inline void swiptLeave(uint id) { swiptNote(1u << 28 | id, 0, 0, uint4(0)); }
inline void swiptReach(uint id) { swiptNote(2u << 28 | id, 0, 0, uint4(0)); }
inline void swiptValue(uint id, ulong path, uint mark, uint4 bits) { swiptNote(3u << 28 | id, mark, path, bits); }
template <typename T> inline void swiptTell(uint id, ulong, T) { swiptReach(id); }
#define SWIPT_TELL(T, MARK, BITS) \
    inline void swiptTell(uint id, ulong path, T v) { swiptValue(id, path, MARK * 8 + 1, uint4(BITS(v), 0, 0, 0)); } \
    inline void swiptTell(uint id, ulong path, T##2 v) { swiptValue(id, path, MARK * 8 + 2, uint4(BITS(v.x), BITS(v.y), 0, 0)); } \
    inline void swiptTell(uint id, ulong path, T##3 v) { swiptValue(id, path, MARK * 8 + 3, uint4(BITS(v.x), BITS(v.y), BITS(v.z), 0)); } \
    inline void swiptTell(uint id, ulong path, T##4 v) { swiptValue(id, path, MARK * 8 + 4, uint4(BITS(v.x), BITS(v.y), BITS(v.z), BITS(v.w))); }
#define SWIPT_FLOAT(v) as_type<uint>(float(v))
#define SWIPT_INT(v) as_type<uint>(int(v))
#define SWIPT_UINT(v) uint(v)
SWIPT_TELL(float, 1, SWIPT_FLOAT)
SWIPT_TELL(half, 1, SWIPT_FLOAT)
SWIPT_TELL(int, 2, SWIPT_INT)
SWIPT_TELL(short, 2, SWIPT_INT)
SWIPT_TELL(char, 2, SWIPT_INT)
SWIPT_TELL(uint, 3, SWIPT_UINT)
SWIPT_TELL(ushort, 3, SWIPT_UINT)
SWIPT_TELL(uchar, 3, SWIPT_UINT)
SWIPT_TELL(bool, 4, SWIPT_UINT)
inline void swiptTell(uint id, ulong path, long v) { swiptValue(id, path, 5 * 8 + 1, uint4(uint(ulong(v)), uint(ulong(v) >> 32), 0, 0)); }
inline void swiptTell(uint id, ulong path, ulong v) { swiptValue(id, path, 6 * 8 + 1, uint4(uint(v), uint(v >> 32), 0, 0)); }
#define SWIPT_PACKED(T) \
    inline void swiptTell(uint id, ulong path, packed_##T##2 v) { swiptTell(id, path, T##2(v)); } \
    inline void swiptTell(uint id, ulong path, packed_##T##3 v) { swiptTell(id, path, T##3(v)); } \
    inline void swiptTell(uint id, ulong path, packed_##T##4 v) { swiptTell(id, path, T##4(v)); }
SWIPT_PACKED(float) SWIPT_PACKED(half) SWIPT_PACKED(int) SWIPT_PACKED(uint) SWIPT_PACKED(short) SWIPT_PACKED(ushort) SWIPT_PACKED(char) SWIPT_PACKED(uchar)
#define SWIPT_MATRIX(T, C, R) inline void swiptTell(uint id, ulong path, metal::T##C##x##R v) { for (uint at = 0; at < C; at++) swiptTell(id, path << 16 | 32768 | at, v[at]); }
#define SWIPT_MATRICES(T) SWIPT_MATRIX(T, 2, 2) SWIPT_MATRIX(T, 2, 3) SWIPT_MATRIX(T, 2, 4) SWIPT_MATRIX(T, 3, 2) SWIPT_MATRIX(T, 3, 3) SWIPT_MATRIX(T, 3, 4) SWIPT_MATRIX(T, 4, 2) SWIPT_MATRIX(T, 4, 3) SWIPT_MATRIX(T, 4, 4)
SWIPT_MATRICES(float) SWIPT_MATRICES(half)
`)
