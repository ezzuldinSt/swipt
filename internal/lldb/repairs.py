"""Repairs in LLDB for Windows what keeps it from debugging an app of an Apple device as
Xcode's does. All of it is done in the memory of the process, at its start.

The assertions. Swift's build with assertions ends LLDB with the session where one fails,
which the ones in Swift's compiler do for ordinary loops, closures, ranges and SwiftUI views
in an expression. The build without them, as the LLDB in Xcode is, has no such checks and goes
on. This makes the one of the other:

- The check of who owns a value, and Swift's own assertions, have switches that only a
  compiler's command line reaches: disable-sil-ownership-verification and assert-continue. A
  switch is told apart by its name, and its place in the object by another one of the same
  kind, verify-abort-on-failure, that is on by default.
- The assertions of C call _wassert of the C runtime, which ends the process. The library's
  import of it is led to a function that counts the call and returns: the code after an
  assertion is what the other build runs.

What an Apple device's objects are like. Swift's reflection, which LLDB reads Swift's values
with, asks the preprocessor (__APPLE__, SWIFT_OBJC_INTEROP) what the system is like, and so
learns of the one LLDB was built for instead of the one it debugs:

- The bit that marks a class as Swift's is 2 on Apple's systems and 1 elsewhere
  (SWIFT_CLASS_IS_SWIFT_MASK). Every Swift class was taken for one of Objective-C: a value was
  shown as its declared class instead of the one it is of, and a class that descends from one
  of Apple's, as each view controller does, not at all. The tests of the bit take either.
- An error of Swift's is an NSError on Apple's systems, and what was thrown lies further on.
- A reference to a class or a protocol of Objective-C was made as one to a Swift type, of
  which nothing is found: a UILabel? was "some". See testdata/objc_reference.c.

A place in the code is told by the instructions around it, for which each has to be there as
often as it is in the versions of Swift this knows. Where something is not as expected it is
left as it is.
"""

import ctypes
import re
import struct
import sys
from ctypes import wintypes

VALUE = 0x70  # from the name in a switch to its value
DEFAULT = 0x78  # from the name to the default: the class it is of, the value, whether it has one


def sections(base):
    head = ctypes.string_at(base, 0x1000)
    pe = struct.unpack_from("<I", head, 0x3C)[0]
    count, optional = struct.unpack_from("<H", head, pe + 6)[0], struct.unpack_from("<H", head, pe + 20)[0]
    found = {}
    for index in range(count):
        name, size, start = struct.unpack_from("<8sII", head, pe + 24 + optional + 40 * index)
        found[name.rstrip(b"\0").decode()] = (base + start, size)
    return found


def library():
    kernel = ctypes.WinDLL("kernel32", use_last_error=True)
    kernel.GetModuleHandleW.restype = ctypes.c_void_p
    kernel.GetModuleHandleW.argtypes = [ctypes.c_wchar_p]
    kernel.VirtualAlloc.restype = ctypes.c_void_p
    kernel.VirtualAlloc.argtypes = [ctypes.c_void_p, ctypes.c_size_t, wintypes.DWORD, wintypes.DWORD]
    kernel.VirtualProtect.argtypes = [ctypes.c_void_p, ctypes.c_size_t, wintypes.DWORD, ctypes.POINTER(wintypes.DWORD)]
    return kernel, kernel.GetModuleHandleW("liblldb.dll")


def switch_on(base, wanted_name):
    found = sections(base)
    (names_at, names_size), (data_at, data_size) = found[".rdata"], found[".data"]
    names, data = ctypes.string_at(names_at, names_size), ctypes.string_at(data_at, data_size)

    def switch(name):
        at = names.find(b"\0" + name + b"\0")
        return -1 if at < 0 else data.find(struct.pack("<QQ", names_at + at + 1, len(name)))

    wanted, known = switch(wanted_name), switch(b"verify-abort-on-failure")
    if wanted < 0 or known < 0:
        return "this LLDB has no such switch"
    same = data[wanted - 16 : wanted - 8] == data[known - 16 : known - 8] and data[wanted + DEFAULT : wanted + DEFAULT + 8] == data[known + DEFAULT : known + DEFAULT + 8]
    on = data[known + VALUE] == 1 and data[known + DEFAULT + 8 : known + DEFAULT + 10] == b"\1\1"
    if not same or not on or data[wanted + VALUE] > 1:
        return "the switch is not laid out as expected"
    ctypes.c_ubyte.from_address(data_at + wanted + VALUE).value = 1
    return "left out"


def import_of(base, wanted):
    """The place in the library's table of imports that holds the address of a function."""
    word = lambda at: ctypes.c_uint32.from_address(base + at).value
    optional = word(0x3C) + 24
    if ctypes.c_uint16.from_address(base + optional).value != 0x20B:
        return 0
    entry = word(optional + 112 + 8)
    while entry and word(entry + 12):
        names, slots = word(entry) or word(entry + 16), word(entry + 16)
        while name := ctypes.c_uint64.from_address(base + names).value:
            if not name >> 63 and ctypes.string_at(base + name + 2) == wanted:
                return base + slots
            names, slots = names + 8, slots + 8
        entry += 20
    return 0


# How often an assertion failed that nothing came of. It outlives the import by a session.
failed = getattr(sys, "swipt_failed", None)


def leave_out_assertions(kernel, base):
    global failed
    slot = import_of(base, b"_wassert")
    if not slot:
        return "this LLDB has none"
    commit_and_reserve, writable, executable = 0x3000, 0x04, 0x20
    page = kernel.VirtualAlloc(None, 0x1000, commit_and_reserve, writable)
    if not page:
        return "no memory for it"
    # The count is on a page of its own, which stays writable: mov rax, counter;
    # lock inc dword ptr [rax]; ret.
    counter = kernel.VirtualAlloc(None, 0x1000, commit_and_reserve, writable)
    if not counter:
        return "no memory for it"
    code = b"\x48\xb8" + struct.pack("<Q", counter) + b"\xf0\xff\x00\xc3"
    ctypes.memmove(page, code, len(code))
    failed = sys.swipt_failed = ctypes.c_uint32.from_address(counter)
    before = wintypes.DWORD()
    if not kernel.VirtualProtect(page, 0x1000, executable, ctypes.byref(before)) or not kernel.VirtualProtect(slot, 8, writable, ctypes.byref(before)):
        return "the memory cannot be changed"
    ctypes.c_uint64.from_address(slot).value = page
    kernel.VirtualProtect(slot, 8, before.value, ctypes.byref(before))
    return "left out"


def change(kernel, address, content):
    before = wintypes.DWORD()
    if not kernel.VirtualProtect(address, len(content), 0x40, ctypes.byref(before)):
        raise OSError("the code cannot be changed")
    ctypes.memmove(address, content, len(content))
    kernel.VirtualProtect(address, len(content), before.value, ctypes.byref(before))
    kernel.FlushInstructionCache(ctypes.c_void_p(-1), ctypes.c_void_p(address), len(content))


def places(code, pattern, times):
    """Where each group of a pattern is, which has to be found that often."""
    found = list(re.finditer(pattern, code, re.DOTALL))
    if len(found) != times:
        raise LookupError("this version of Swift is not known here (%d of %d)" % (len(found), times))
    return [match.start(group) for match in found for group in range(1, match.re.groups + 1)]


# The reader of metadata is there twice, as LLDB uses it in two ways.
CLASS_MARKS = (
    # readAddressOfNominalTypeDescriptor, for the class and for the ones it descends from
    rb"\x48\x8b\x43\x10\xf6\x40\x20(\x01)\x75\x2f\x48\xc7\x06\0\0\0\0\xc6\x46\x08\0",
    rb"\x0f\x11\x03\x48\x89\x43\x10\xf6\x40\x20(\x01)\x75\x9f\xe9",
    # getClassMetadataBounds
    rb"\xf6\x41\x20(\x01)\x75\x31\xb9\x03\0\0\0\xba\x0a\0\0\0\xb8\x50\0\0\0",
    # readNominalTypeFromClassMetadata, twice for the assertion before it, and answered by the
    # one copy in a register and by the other in memory
    rb"\x49\x8b\x46\x10\xf6\x40\x20(\x01)\x75.(?:\x31\xc0|\x48\xc7\x06\0\0\0\0)\xeb",
    rb"\x49\x8b\x46\x10\xf6\x40\x20(\x01)\x74.(?:\x0f\xb6\x8c\x24.{4})?\x41\x0f\x10\x06",
    # readMetadataAndValueErrorExistential
    rb"\x48\x81\xf9\xff\x07\0\0\x72\x0a\xf6\x40\x20(\x01)\x0f\x85\xea\0\0\0\x0f\xb6\x6b\x08",
)

# In the same: from the error to the type of what was thrown, and to the value.
ERROR_DISTANCES = rb"\x72\x0a\xf6\x40\x20.\x0f\x85\xea\0\0\0\x0f\xb6\x6b\x08\x48\x8b\x1b\x48\x8d\x43(\x10)\x48\x89\x44\x24.{150,190}?\x48\x8d\x0c\x03\x48\x83\xc1(\x20)\x48\xf7\xd0\x48\x21\xc8"


def read_classes(kernel, base, start, code):
    marks = [at for pattern in CLASS_MARKS for at in places(code, pattern, 2)]
    errors = places(code, ERROR_DISTANCES, 2)
    for at in marks:
        change(kernel, start + at, b"\x03")
    for at, distance in zip(errors, b"\x28\x48" * 2):
        change(kernel, start + at, bytes([distance]))
    return "read as they are"


# TypeRefBuilder::createNominalType: it saves eight registers, twelve bytes that a jump takes.
SAVED = b"\x41\x57\x41\x56\x41\x55\x41\x54\x56\x57\x55\x53"
CREATE_NOMINAL = rb"(\x41\x57)\x41\x56\x41\x55\x41\x54\x56\x57\x55\x53\x48\x81\xec\x98\0\0\0\x48\x89\xd7\x48\x89\xce\x0f\x57\xc0\x0f\x29\x44\x24\x20\x48\xc7\x44\x24\x30\0\0\0\0\x4c\x89\x84\x24\x80\0\0\0\x4c\x89\x44\x24\x40\x48\x8d\x4c\x24\x20\x4c\x8d\x44\x24\x40\x31\xd2\xe8.{4}\x48\x8b\x54\x24\x28\x48\x3b\x54\x24\x30"
OBJC_REFERENCE = bytes.fromhex(
    "534883ec2048b88877665544332211ffd04885c00f84cf000000837808010f85c500000048837830000f85ba00000048"
    "89c14883c11048837828107203488b094c8b48204983f9050f829b0000008039530f85920000008079016f0f85880000"
    "008a510280c2c680faf7727dba020000004531c0448a14114180c2d04180fa0977174f8d048048ffc2450fb6d24f8d04"
    "424939d175de4c89ca4e8d140249ffc24d39ca7544460fb64c09ff4183f95074064183f94375324d85c074154989ca4d"
    "89c3418a1c1241881a49ffc249ffcb75f142c60401004c89402031c94180f9430f95c183c10d8948084883c4205bc3"
)


def refer_to_objc(kernel, base, start, code):
    function = start + places(code, CREATE_NOMINAL, 1)[0]
    page = kernel.VirtualAlloc(None, 0x1000, 0x3000, 0x04)
    if not page:
        raise MemoryError("no memory for it")
    jump = lambda to: b"\x48\xb8" + struct.pack("<Q", to) + b"\xff\xe0"  # mov rax, to; jmp rax
    beginning = SAVED + jump(function + len(SAVED))
    ahead = OBJC_REFERENCE.replace(struct.pack("<Q", 0x1122334455667788), struct.pack("<Q", page))
    ctypes.memmove(page, beginning.ljust(64, b"\xcc") + ahead, 64 + len(ahead))
    before = wintypes.DWORD()
    if not kernel.VirtualProtect(page, 0x1000, 0x20, ctypes.byref(before)):
        raise OSError("the memory cannot be changed")
    change(kernel, function, jump(page + 64))
    return "read as they are"


def repairs(kernel, base):
    yield "Swift's ownership check", lambda: switch_on(base, b"disable-sil-ownership-verification")
    yield "Swift's own assertions", lambda: switch_on(base, b"assert-continue")
    yield "Swift's assertions of C", lambda: leave_out_assertions(kernel, base)
    start, size = sections(base)[".text"]
    code = ctypes.string_at(start, size)
    yield "Swift classes and errors of Apple's systems", lambda: read_classes(kernel, base, start, code)
    yield "references to Objective-C", lambda: refer_to_objc(kernel, base, start, code)


def __lldb_init_module(debugger, internal_dict):
    # The sessions of an LLDB share its memory, and each imports this script.
    if done := getattr(sys, "swipt_repairs", None):
        for what, outcome in done:
            print(what + ": " + outcome)
        return
    kernel, base = library()
    done = sys.swipt_repairs = []
    if not base:
        print("liblldb.dll is not loaded")
        return
    for what, repair in repairs(kernel, base):
        try:
            outcome = repair()
        except Exception as failure:
            outcome = str(failure)
        done.append((what, outcome))
        print(what + ": " + outcome)
