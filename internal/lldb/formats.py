"""Shows values of an app that LLDB's own formatters pass by, mostly by handing them to the
ones that would show them. Nothing is run in the app for it.

- A weak property comes as Customer?, a name that the formatter for optionals is not registered
  for and a type that it cannot take the weak from, and with what the app keeps of it: where
  the object is noted instead of the object.
- An NSError in an `any Error` was not thrown by Swift, which is where LLDB ends.
- Foundation does not describe what is in its URL, Date and UUID.
- A @Published property keeps its value in itself until something listens to it, and then in an
  object of Combine's, of which LLDB knows nothing.
- An enum with a single case is what the case carries, so Swift 6.4 loses the enum on the way
  and shows nothing. The program tells the case's name, and of what it carries the type.
"""

import datetime
import struct
import uuid

import lldb

CATEGORY = "swipt"


def word(process, address):
    error = lldb.SBError()
    value = process.ReadPointerFromMemory(address, error)
    return value if error.Success() else 0


def with_words(value, name, words, type_):
    data = lldb.SBData.CreateDataFromUInt64Array(value.GetProcess().GetByteOrder(), 8, words)
    return value.CreateValueFromData(name, data, type_)


def under_other_name(type_, _):
    # The canonical type is shown as Customer? too, but is called Swift.Optional<Customer>.
    return (type_.GetName() or "").endswith("?")


def optional(value):
    """What a weak property refers to: an object as what it is, or none."""
    plain = value.GetNonSyntheticValue()
    words = list(plain.GetData().uint64s)
    if not words or len(words) > 2:
        return None
    # A Swift object that weak references exist to has a note of its own beside it, which
    # begins with the object's address, and which the reference gives with the lowest bit set.
    # A pointer that is a value itself has the highest one.
    if words[0] & 3 == 1 and not words[0] >> 63:
        words[0] = word(value.GetProcess(), words[0] & ~3)
    kind = value.GetTarget().FindFirstType("NSObject")
    if not words[0] or not kind.IsValid():
        return None
    # The object tells its class by itself, whatever is given as one.
    return with_words(value, value.GetName(), words[:1], kind.GetPointerType()).GetDynamicValue(lldb.eDynamicDontRunTarget)


class Optional:
    def __init__(self, value, _):
        self.value = value
        self.update()

    def update(self):
        self.shown = optional(self.value)
        return False

    def num_children(self):
        return self.shown.GetNumChildren() if self.shown else 0

    def get_child_at_index(self, index):
        return self.shown.GetChildAtIndex(index)

    def get_child_index(self, name):
        return self.shown.GetIndexOfChildWithName(name)

    def has_children(self):
        return bool(self.shown)


def optional_summary(value, _):
    shown = optional(value)
    return (shown.GetSummary() or shown.GetValue() or "") if shown else "nil"


def published(value):
    """What a @Published property holds."""
    plain = value.GetNonSyntheticValue()
    process, at, kind = value.GetProcess(), plain.GetLoadAddress(), plain.GetType().GetTemplateArgumentType(0)
    if at == lldb.LLDB_INVALID_ADDRESS or not kind.IsValid():
        return None
    # An enum of the value and of the object, with a byte behind the bigger one that tells which.
    error = lldb.SBError()
    which = process.ReadUnsignedFromMemory(at + max(kind.GetByteSize(), 8), 1, error)
    if error.Fail() or which > 1:
        return None
    if which == 1:
        subject = word(process, at)
        place = variables(process, subject).get("currentValue") if subject else None
        if not place:
            return None
        at = subject + place
    # LLDB makes no value of a Swift type from an address, but from what is there.
    size = kind.GetByteSize()
    held = process.ReadMemory(at, size, error) if size else b""
    if error.Fail() or not held:
        return None
    data = lldb.SBData()
    data.SetData(error, held, process.GetByteOrder(), process.GetAddressByteSize())
    shown = value.CreateValueFromData(value.GetName(), data, kind)
    if not shown.IsValid() or shown.GetError().Fail():
        return None
    dynamic = shown.GetDynamicValue(lldb.eDynamicDontRunTarget)
    return dynamic if dynamic.IsValid() else shown


class Published(Optional):
    def update(self):
        self.shown = published(self.value)
        return False


def published_summary(value, _):
    shown = published(value)
    return (shown.GetSummary() or shown.GetValue() or "") if shown else ""


def error_summary(value, _):
    """An error LLDB has not found the type of: an NSError."""
    plain = value.GetNonSyntheticValue()
    at = plain.GetData().uint64s[:1]
    kind = value.GetTarget().FindFirstType("NSError")
    if not at or not at[0] or not kind.IsValid():
        return ""
    return with_words(value, "error", at, kind.GetPointerType()).GetSummary() or ""


def variables(process, object_):
    """Where the properties of an object of a Swift class are in it, by their names."""
    found, kind = {}, word(process, object_) & 0x0000000FFFFFFFF8
    data = word(process, kind + 32) & 0x00007FFFFFFFFFF8
    error = lldb.SBError()
    if process.ReadUnsignedFromMemory(data, 4, error) & 0x80000000:  # What the runtime made of it.
        data = word(process, data + 8)
        if data & 1:
            data = word(process, data & ~1)
    listed = word(process, (data & 0x00007FFFFFFFFFFF) + 48) & 0x00007FFFFFFFFFFF
    if not listed or error.Fail():
        return found
    size, count = process.ReadUnsignedFromMemory(listed, 4, error), process.ReadUnsignedFromMemory(listed + 4, 4, error)
    for index in range(min(count, 64)):
        at = listed + 8 + index * size
        offset = process.ReadUnsignedFromMemory(word(process, at) & 0x00007FFFFFFFFFFF, 4, error)
        name = process.ReadCStringFromMemory(word(process, at + 8) & 0x00007FFFFFFFFFFF, 128, error)
        if error.Fail():
            break
        found[name] = offset
    return found


def swift_text(process, address):
    """A Swift string: up to 15 bytes in itself, or a count and the storage's address."""
    error = lldb.SBError()
    held = process.ReadMemory(address, 16, error)
    if error.Fail() or not held:
        return None
    count, storage = struct.unpack("<QQ", held)
    if storage >> 61 == 7:
        text = held[: storage >> 56 & 15]
    else:
        # The characters come after the storage's header.
        count = min(count & 0x0000FFFFFFFFFFFF, 4096)
        text = process.ReadMemory((storage & 0x0FFFFFFFFFFFFFFF) + 32, count, error) if count else b""
        if error.Fail():
            return None
    return text.decode("utf-8", "replace")


def url_summary(value, _):
    process, at = value.GetProcess(), list(value.GetNonSyntheticValue().GetData().uint64s)[:1]
    if not at or not at[0]:
        return ""
    # The URL's object has another one of what the text was found to be made of.
    parsed = word(process, at[0] + variables(process, at[0]).get("_parseInfo", 0))
    place = variables(process, parsed).get("urlString") if parsed else None
    text = swift_text(process, parsed + place) if place else None
    return "" if text is None else '"' + text + '"'


def content(value, size):
    plain, error = value.GetNonSyntheticValue(), lldb.SBError()
    held = bytes(plain.GetData().uint8s)
    if len(held) < size and plain.GetLoadAddress() != lldb.LLDB_INVALID_ADDRESS:
        held = value.GetProcess().ReadMemory(plain.GetLoadAddress(), size, error) or b""
    return held[:size] if len(held) >= size else None


def date_summary(value, _):
    held = content(value, 8)
    if held is None:
        return ""
    try:
        # Seconds since 2001.
        at = datetime.datetime(2001, 1, 1) + datetime.timedelta(seconds=struct.unpack("<d", held)[0])
    except (OverflowError, ValueError):
        return ""
    return at.strftime("%Y-%m-%d %H:%M:%S") + (".%03d" % (at.microsecond // 1000) if at.microsecond >= 1000 else "") + " UTC"


def uuid_summary(value, _):
    held = content(value, 16)
    return str(uuid.UUID(bytes=held)).upper() if held else ""


# The enums of a module by their names, with the symbols of their descriptors, and what was found
# out of each: the case's name and what it carries, or None.
enums, singles = {}, {}
# The names that no module had, with how many modules there were.
absent = {}
DESCRIPTOR = "nominal type descriptor for "
SYMBOLS_MOST = 400000


def single(type_, _):
    """Whether a type is an enum with one case that carries something."""
    return bool(type_.GetTypeFlags() & lldb.eTypeIsEnumeration and type_.GetTypeFlags() & lldb.eTypeIsSwift and case_of(type_))


def case_of(type_):
    # A type of a running program does not tell its module: it is one of those with debug
    # information then.
    module, name = type_.GetModule(), type_.GetName() or ""
    if module.IsValid():
        return case_in(module, name)
    target = lldb.swipt_debugger.GetSelectedTarget() if hasattr(lldb, "swipt_debugger") else None
    if not target or absent.get(name) == target.GetNumModules():
        return None
    for module in target.module_iter():
        if module.GetNumCompileUnits() and name in enums_of(module):
            return case_in(module, name)
    absent[name] = target.GetNumModules()
    return None


def enums_of(module):
    key = module.GetUUIDString() or str(module.GetFileSpec())
    if key not in enums:
        # LLDB does not tell a type's mangled name, which its descriptors are found by.
        enums[key] = {}
        if module.GetNumSymbols() <= SYMBOLS_MOST:
            for symbol in module:
                mangled = symbol.GetMangledName() or ""
                if mangled.endswith("OMn") and (symbol.GetName() or "").startswith(DESCRIPTOR):
                    enums[key][symbol.GetName()[len(DESCRIPTOR):]] = mangled[:-2]
    return enums[key]


def case_in(module, name):
    mangled = enums_of(module).get(name)
    if not mangled:
        return None
    key = module.GetUUIDString(), name
    if key not in singles:
        singles[key] = only_case(module, mangled)
    return singles[key]


def only_case(module, mangled):
    """The name of an enum's only case and the mangled type of what it carries. Both are in the
    enum's field descriptor, which goes with its context descriptor."""

    def at(name):
        symbol = module.FindSymbol(name)
        return symbol.GetStartAddress() if symbol and symbol.IsValid() else None

    def read(address, size):
        error = lldb.SBError()
        section = address.GetSection()
        offset = address.GetFileAddress() - section.GetFileAddress()
        if not section.IsValid() or offset < 0:
            return b""
        size = min(size, section.GetByteSize() - offset)
        return section.GetSectionData(offset, size).ReadRawData(error, 0, size) or b"" if size > 0 else b""

    def follow(address, offset):
        held = read(lldb.SBAddress(address.GetSection(), address.GetOffset() + offset), 4)
        if len(held) != 4:
            return None
        target = address.GetFileAddress() + offset + struct.unpack("<i", held)[0]
        found = module.ResolveFileAddress(target)
        return found if found.IsValid() else None

    context, fields = at(mangled + "Mn"), at(mangled + "MF")
    counts = read(context, 28)[20:] if context else b""
    head = read(fields, 28) if fields else b""
    if len(counts) != 8 or len(head) != 28 or struct.unpack("<II", counts) != (1, 0) or struct.unpack("<I", head[12:16])[0] != 1:
        return None
    name = follow(fields, 24)
    if not name:
        return None
    carried = follow(fields, 20)
    return (read(name, 256).split(b"\0")[0].decode("utf-8", "replace"), read(carried, 256).split(b"\0")[0] if carried else b"")


# What is read of a payload without LLDB: the mangled type, its size and how.
SIMPLE = {
    b"SS": (16, None), b"Si": (8, "<q"), b"Su": (8, "<Q"), b"Sd": (8, "<d"), b"Sf": (4, "<f"), b"Sb": (1, "<?"),
    b"s5Int32V": (4, "<i"), b"s6UInt32V": (4, "<I"), b"s5Int64V": (8, "<q"), b"s6UInt64V": (8, "<Q"), b"s5Int16V": (2, "<h"), b"s6UInt16V": (2, "<H"), b"s4Int8V": (1, "<b"), b"s5UInt8V": (1, "<B"),
}


def carried_text(value, mangled):
    """What a case carries: one of the simple types, with a label or not."""
    label = ""
    for simple in SIMPLE:
        if mangled == simple:
            break
        rest = mangled[len(simple):]
        # A tuple of one with a label: the type, the length of the label, the label, "_t".
        if mangled.startswith(simple) and rest.endswith(b"_t"):
            digits = len(rest) - len(rest.lstrip(b"0123456789"))
            if digits and int(rest[:digits]) == len(rest) - digits - 2:
                label = rest[digits:-2].decode("utf-8", "replace") + ": "
                break
    else:
        return "…"
    size, how = SIMPLE[simple]
    held = content(value, size)
    if held is None:
        return label + "…"
    if how:
        shown = struct.unpack(how, held)[0]
        return label + (str(shown).lower() if isinstance(shown, bool) else repr(shown))
    address = value.GetNonSyntheticValue().GetLoadAddress()
    text = swift_text(value.GetProcess(), address) if address != lldb.LLDB_INVALID_ADDRESS else None
    return label + ("…" if text is None else '"' + text + '"')


def single_summary(value, _):
    case = case_of(value.GetType())
    return case[0] + "(" + carried_text(value, case[1]) + ")" if case else ""


def __lldb_init_module(debugger, _):
    lldb.swipt_debugger = debugger
    here = __name__
    for command in (
        "type synthetic add -w %s -l %s.Optional --recognizer-function %s.under_other_name" % (CATEGORY, here, here),
        "type summary add -w %s -e -v -F %s.optional_summary --recognizer-function %s.under_other_name" % (CATEGORY, here, here),
        'type summary add -w %s -x "^(any )?(Swift[.])?Error$" -F %s.error_summary' % (CATEGORY, here),
        'type synthetic add -w %s -x "^(Combine[.])?Published<.*>$" -l %s.Published' % (CATEGORY, here),
        'type summary add -w %s -e -x "^(Combine[.])?Published<.*>$" -F %s.published_summary' % (CATEGORY, here),
        'type summary add -w %s "Foundation.URL" -F %s.url_summary' % (CATEGORY, here),
        'type summary add -w %s "Foundation.Date" -F %s.date_summary' % (CATEGORY, here),
        'type summary add -w %s "Foundation.UUID" -F %s.uuid_summary' % (CATEGORY, here),
        "type summary add -w %s -v -F %s.single_summary --recognizer-function %s.single" % (CATEGORY, here, here),
        "type category enable %s" % CATEGORY,
    ):
        debugger.HandleCommand(command)
