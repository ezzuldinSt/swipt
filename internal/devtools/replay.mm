// What Swipt adds to an app of the device to replay a capture of its GPU work there. LLDB compiles
// this inside the app and keeps it (`expression --top-level`), as it has no headers of iOS's: what
// is used is declared here, and functions are looked up by their names.
//
// The replaying is done by Apple's own engine, GPUToolsReplay, which is on every device; Xcode
// drives it from its app MTLReplayer. It opens a capture, plays it up to any call, and hands over
// what a texture or a buffer holds then.
//
// The names of parameters and variables end in an underscore: LLDB looks for a name among the
// app's symbols first, and an app has such as "width".

extern "C" {
void *dlopen(const char *, int);
void *dlsym(void *, const char *);
}
#define SWIPT_C(type_, name_) ((type_)dlsym((void *)-2, name_))

struct SwiptSize { unsigned long width_, height_, depth_; };
struct SwiptRange { unsigned long location_, length_; };
struct SwiptRect { unsigned long x_, y_, width_, height_; };

@protocol SwiptAny
- (id)alloc;
- (id)init;
- (id)new;
- (id)retain;
- (void)release;
- (id)copy;
- (bool)isEqual:(id)other_;
- (id)description;
- (id)localizedDescription;
- (const char *)UTF8String;
- (id)stringWithUTF8String:(const char *)text_;
- (void)appendFormat:(id)format_, ...;
- (id)fileURLWithPath:(id)path_;
- (void)addObject:(id)object_;
- (id)objectAtIndex:(unsigned long)index_;
- (id)objectAtIndexedSubscript:(unsigned long)index_;
- (unsigned long)count;
- (id)data;
- (unsigned long)length;
- (id)unarchiveObjectWithData:(id)data_;
- (id)objectForKey:(id)key_;
- (id)error;
- (id)domain;
- (void)setMaxTessellationFactor:(unsigned long)most_;
- (void)setTessellationFactorScaleEnabled:(bool)on_;
- (void)setTessellationPartitionMode:(unsigned long)mode_;
- (id)texture2DDescriptorWithPixelFormat:(unsigned long)format_ width:(unsigned long)width_ height:(unsigned long)height_ mipmapped:(bool)mipmapped_;
- (void)setUsage:(unsigned long)usage_;
- (id)colorAttachments;
- (void)setTexture:(id)texture_;
- (id)newTextureWithDescriptor:(id)descriptor_;
- (id)renderCommandEncoderWithDescriptor:(id)descriptor_;
- (void)endEncoding;
- (long)code;
- (const void *)bytes;
- (bool)writeToFile:(id)path_ atomically:(bool)whole_;
- (id)name;
- (id)label;
// A GPU
- (id)device;
- (unsigned)acceleratorPort;
- (id)initWithAcceleratorPort:(unsigned)port_;
- (void)initLimits;
- (void)initFeatureQueries;
- (void)initWorkarounds;
- (void)setupDeferred;
- (id *)hwResourcePools;
// GPUToolsReplay
- (id)initWithContext:(void *)context_;
- (bool)load:(id)url_ error:(id *)error_;
- (id)fetch:(id)batch_;
- (id)update:(id)batch_;
- (void)setShaderSource:(id)source_;
- (bool)isKindOfClass:(id)class_;
- (bool)respondsToSelector:(SEL)selector_;
- (id)arrayWithObject:(id)object_;
- (id)stringWithContentsOfFile:(id)path_ encoding:(unsigned long)encoding_ error:(id *)error_;
- (void)appendString:(id)text_;
- (id)stringByReplacingOccurrencesOfString:(id)text_ withString:(id)other_;
- (id)stringWithFormat:(id)format_, ...;
- (id)newBufferWithLength:(unsigned long)length_ options:(unsigned long)options_;
- (void *)contents;
- (unsigned long long)gpuAddress;
- (void)useResource:(id)resource_ usage:(unsigned long)usage_;
- (void)useResource:(id)resource_ usage:(unsigned long)usage_ stages:(unsigned long)stages_;
- (void)addCompletedHandler:(void (^)(id))handler_;
- (void)setScissorRect:(struct SwiptRect)rect_;
- (void)setCompletionHandler:(void (^)(id))handler_;
- (void)setRequests:(id)requests_;
- (void)setStreamRef:(unsigned long)number_;
- (void)setDispatchUID:(unsigned long)call_;
- (void)setSolid:(bool)filled_;
- (void)setSize:(struct SwiptSize)size_;
- (void)setSlice:(unsigned)slice_;
- (void)setLevel:(unsigned)level_;
- (void)setDepth:(unsigned)depth_;
- (void)setPlane:(unsigned)plane_;
- (void)setResolveMultisampleTexture:(bool)resolves_;
- (void)setRange:(struct SwiptRange)range_;
// Metal
- (id)baseObject;
- (id)newCommandQueue;
- (id)commandBuffer;
- (id)counterSets;
- (bool)supportsCounterSampling:(unsigned long)point_;
- (void)setCounterSet:(id)set_;
- (void)setSampleCount:(unsigned long)count_;
- (void)setStorageMode:(unsigned long)mode_;
- (id)newCounterSampleBufferWithDescriptor:(id)descriptor_ error:(id *)error_;
- (id)resolveCounterRange:(struct SwiptRange)range_;
- (id)sampleBufferAttachments;
- (id)sampleBuffer;
- (void)setSampleBuffer:(id)buffer_;
- (void)setStartOfVertexSampleIndex:(unsigned long)index_;
- (void)setEndOfVertexSampleIndex:(unsigned long)index_;
- (void)setStartOfFragmentSampleIndex:(unsigned long)index_;
- (void)setEndOfFragmentSampleIndex:(unsigned long)index_;
- (void)setStartOfEncoderSampleIndex:(unsigned long)index_;
- (void)setEndOfEncoderSampleIndex:(unsigned long)index_;
- (void)setDispatchType:(unsigned long)type_;
- (double)GPUStartTime;
- (double)GPUEndTime;
// Metal 4
- (id)newCompilerWithDescriptor:(id)descriptor_ error:(id *)error_;
- (id)source;
- (id)stringByTrimmingCharactersInSet:(id)set_;
- (id)whitespaceAndNewlineCharacterSet;
- (id)controlCharacterSet;
- (void)formUnionWithCharacterSet:(id)set_;
- (id)mutableCopy;
- (void)setSource:(id)source_;
- (id)newMTL4CommandQueue;
- (id)newCommandBuffer;
- (void)addFeedbackHandler:(void (^)(id))handler_;
- (id)newResidencySetWithDescriptor:(id)descriptor_ error:(id *)error_;
- (void)addAllocation:(id)allocation_;
- (void)commit;
- (void)addResidencySet:(id)set_;
- (void)setType:(long)type_;
- (void)setCount:(unsigned long)count_;
- (id)newCounterHeapWithDescriptor:(id)descriptor_ error:(id *)error_;
- (void)writeTimestampIntoHeap:(id)heap_ atIndex:(unsigned long)index_;
- (void)writeTimestampWithGranularity:(long)exactly_ afterStage:(unsigned long)stage_ intoHeap:(id)heap_ atIndex:(unsigned long)index_;
- (unsigned long long)queryTimestampFrequency;
@end
typedef id<SwiptAny> SwiptObject;

SwiptObject swiptClass(const char *name_) { return (SwiptObject)SWIPT_C(id (*)(const char *), "objc_getClass")(name_); }
SwiptObject swiptString(const char *text_) { return (SwiptObject)[swiptClass("NSString") stringWithUTF8String:text_]; }
const char *swiptWords(id error_, const char *otherwise_) {
	return error_ ? [(SwiptObject)[(SwiptObject)error_ localizedDescription] UTF8String] : otherwise_;
}

// swiptDevice answers the GPU as the engine is to have it: the function it chooses its device with is
// led here, which is given the capture and takes no notice of it.
//
// It is another than the app's. Each has the GPU's memory to itself, and counts its own textures. So
// nothing that a shader of the capture gets to by an address or a number is the running app's, as if
// the engine were an app of its own, which is how Xcode has it. Metal itself makes one for an app,
// by these steps.
SwiptObject swiptGPU = 0;
bool swiptUsed = false;

// SwiptCode is what a function of the driver has among its instructions: where it notes that it has
// done something that it does once, which it compares with -1 before, and the first block it makes.
struct SwiptCode { long *once_[8]; unsigned long count_; const unsigned *block_; };
struct SwiptCode swiptRead(const unsigned *code_) {
	struct SwiptCode read_ = {{0}, 0, 0};
	for (unsigned long at_ = 0; code_ && at_ < 4096; at_++) {
		unsigned page_ = code_[at_], next_ = code_[at_ + 1], then_ = code_[at_ + 2], one_ = page_ & 31;
		// pacibsp begins the next function.
		if (at_ && page_ == 0xd503237f) break;
		// adrp x, page
		if ((page_ & 0x9f000000) != 0x90000000) continue;
		long pages_ = (long)((unsigned long)((page_ >> 5 & 0x7ffff) << 2 | (page_ >> 29 & 3)) << 43) >> 31;
		unsigned long from_ = ((unsigned long)(code_ + at_) & ~0xfffUL) + pages_, offset_ = next_ >> 10 & 0xfff;
		// ldr x, [x, #offset]; cmn x, #1
		if ((next_ & 0xffc003ff) == (0xf9400000 | one_ << 5 | one_) && then_ == (0xb100041f | one_ << 5) && read_.count_ < 8) read_.once_[read_.count_++] = (long *)(from_ + offset_ * 8);
		// add x, x, #offset; pacia x, of the block
		if (!read_.block_ && (next_ & 0xffc003ff) == (0x91000000 | one_ << 5 | one_) && (then_ & 0xfffffc1f) == (0xdac10000 | one_)) read_.block_ = (const unsigned *)(from_ + offset_);
	}
	return read_;
}

// swiptReports gives both devices a queue to report their use on now and then, as they commit work.
// This too is made for one device only, and the driver takes it to be there. What a device has for its
// reports is told by the types: its name, which is the same for both, follows the queue.
bool swiptReports(SwiptObject device_, SwiptObject own_) {
	void *found_ = SWIPT_C(void *(*)(id, const char *), "class_getInstanceVariable")(SWIPT_C(id (*)(id), "object_getClass")(device_), "_telemetry");
	const char *type_ = found_ ? SWIPT_C(const char *(*)(void *), "ivar_getTypeEncoding")(found_) : 0;
	const char *(*part_)(const char *, const char *) = SWIPT_C(const char *(*)(const char *, const char *), "strstr");
	if (!type_ || !part_(type_, "\"backtraceQueue\"")) return true;
	if (!part_(type_, "\"backtraceQueue\"@\"NSObject<OS_dispatch_queue>\"\"deviceName\"@\"NSString\"")) return false;
	long at_ = SWIPT_C(long (*)(void *), "ivar_getOffset")(found_);
	unsigned long *theirs_ = (unsigned long *)((char *)(void *)device_ + at_), *ours_ = (unsigned long *)((char *)(void *)own_ + at_);
	void *(*queue_)(const char *, void *) = SWIPT_C(void *(*)(const char *, void *), "dispatch_queue_create");
	for (unsigned long word_ = 1; word_ < 32; word_++) {
		// Below that are no objects, but the marks of a mutex.
		if (ours_[word_] < 0x100000000 || ours_[word_] != theirs_[word_] || ![(SwiptObject)(void *)ours_[word_] isKindOfClass:swiptClass("NSString")]) continue;
		if (!ours_[word_ - 1]) ours_[word_ - 1] = (unsigned long)queue_("swipt.replay", 0);
		if (!theirs_[word_ - 1]) theirs_[word_ - 1] = (unsigned long)queue_("swipt.app", 0);
		return true;
	}
	return false;
}

// swiptReady has the driver prepare another device than the app's for work, and tells whether it is.
// The driver does that for the first that makes a queue, and for no other: for Metal's own, which the
// app needs. So it is made to forget that it has, in the method and in the block that this does once.
// What else it does once is the same for all.
bool swiptReady(SwiptObject device_, SwiptObject own_) {
	const char *step_ = "setupDeferred";
	void *found_ = SWIPT_C(void *(*)(id, SEL), "class_getInstanceMethod")(SWIPT_C(id (*)(id), "object_getClass")(device_), SWIPT_C(SEL (*)(const char *), "sel_registerName")(step_));
	if (!found_) return false;
	[device_ setupDeferred];
	struct SwiptCode method_ = swiptRead((const unsigned *)((unsigned long)SWIPT_C(void *(*)(void *), "method_getImplementation")(found_) & 0x7fffffffffff));
	if (![device_ hwResourcePools] || method_.count_ != 1 || !method_.block_) return false;
	struct SwiptCode block_ = swiptRead(method_.block_);
	// Should the app itself come between, it is prepared twice, and this one not yet.
	for (unsigned long try_ = 0; try_ < 3 && ![own_ hwResourcePools]; try_++) {
		for (unsigned long index_ = 0; index_ < block_.count_; index_++) *block_.once_[index_] = 0;
		*method_.once_[0] = 0;
		[own_ setupDeferred];
	}
	return [own_ hwResourcePools] && swiptReports(device_, own_);
}

extern "C" id swiptDevice(void *) {
	if (swiptGPU) return swiptGPU;
	SwiptObject device_ = (SwiptObject)SWIPT_C(id (*)(void), "MTLCreateSystemDefaultDevice")();
	// In an app that was started for captures Metal hands out one that records what it is told, around
	// the one that does it.
	while (device_ && SWIPT_C(const char *(*)(const char *, const char *), "strstr")(SWIPT_C(const char *(*)(id), "object_getClassName")(device_), "Capture") && [device_ baseObject]) device_ = (SwiptObject)[device_ baseObject];
	const char *steps_[] = {"acceleratorPort", "initWithAcceleratorPort:", "initLimits", "initFeatureQueries", "initWorkarounds", "hwResourcePools"};
	bool known_ = device_ != 0;
	for (unsigned long index_ = 0; index_ < 6 && known_; index_++) known_ = [device_ respondsToSelector:SWIPT_C(SEL (*)(const char *), "sel_registerName")(steps_[index_])];
	SwiptObject own_ = known_ ? (SwiptObject)[(SwiptObject)[(SwiptObject)SWIPT_C(id (*)(id), "object_getClass")(device_) alloc] initWithAcceleratorPort:[device_ acceleratorPort]] : 0;
	[own_ initLimits];
	[own_ initFeatureQueries];
	[own_ initWorkarounds];
	swiptGPU = own_ && swiptReady(device_, own_) ? own_ : (SwiptObject)[device_ retain];
	return swiptGPU;
}
void *swiptDeviceFrom[] = {(void *)swiptDevice};
// swiptDeviceAt tells where that is, and nothing when it is the one that Metal hands out.
extern "C" unsigned long swiptDeviceAt(void) {
	id given_ = SWIPT_C(id (*)(void), "MTLCreateSystemDefaultDevice")();
	return swiptDevice(0) == given_ ? 0 : (unsigned long)swiptDeviceFrom[0];
}
// swiptMine tells of a queue, a command buffer or an encoder whether it is the engine's: the app may
// go on drawing with the same classes.
bool swiptMine(id one_) { return swiptGPU && [(SwiptObject)one_ device] == swiptGPU; }

// A patch is divided into triangles by factors of the app's. The engine tells only the corners of
// the patch itself: it makes a pipeline that takes no factor above 1. While swiptMost is set that one
// takes factors up to it, multiplied by swiptScale if that is not 0, and divides by swiptPartition,
// as the app's own does.
unsigned long swiptMost = 0, swiptPartition = 0;
float swiptScale = 0;
void swiptDivide(void);

SwiptObject swiptService = 0;
void *swiptDone = 0;
SwiptObject swiptAnswer = 0;
// swiptAsked counts the requests: an answer that comes after its request was given up is not
// taken for the next one's.
unsigned long swiptAsked = 0;

// The GPU gives up work that takes it too long, and then all that comes after it. The engine says
// nothing of that and answers what the textures held before, so its command buffers are watched
// while something is asked of it. swiptFault is what the GPU said first.
bool swiptAsks = false;
// swiptOpen counts the commits of Metal 4 that the queue has told nothing of yet: that comes a
// little after the engine's answer.
volatile long swiptOpen = 0;
SwiptObject swiptFault = 0;
typedef id (*SwiptMaker)(id, SEL, id);
SwiptMaker swiptMakeBuffer = 0;
SEL swiptBufferWith = 0;
void swiptWatch(SwiptObject device_);
void swiptForget(void);
const char *swiptLost(const char *failure_);

// swiptReplayLoad opens a capture in the app's folder. The engine leaves it to its host to make
// the root of its memory pools; pools_, ready_ and init_ are functions of the engine. It is made to
// open one capture and end, so that each is given an engine of its own, as it has a device.
void *swiptRoot = 0;
extern "C" const char *swiptReplayLoad(const char *folder_, unsigned long pools_, unsigned long ready_, unsigned long init_) {
	int (*make_)(void **, void *, void *, void *) = (int (*)(void **, void *, void *, void *))pools_;
	void *(*zeroed_)(unsigned long, unsigned long) = SWIPT_C(void *(*)(unsigned long, unsigned long), "calloc");
	if (!swiptRoot) {
		int (*set_)(const char *, const char *, int) = SWIPT_C(int (*)(const char *, const char *, int), "setenv");
		// By default it asks for a kind of queue that only Apple's own apps are given.
		set_("MTLREPLAYER_LOCK_PARAM_BUFFER_SIZE_TO_MAX", "0", 1);
		// The buffers are to be at the addresses that the capture has for them, whatever it has of
		// those in others: it was moved to where there is room.
		set_("MTLREPLAYER_ALLOW_BUFFER_PINNING", "1", 1);
		set_("MTLREPLAYER_BUFFER_PINNING_REQUIRES_AB", "0", 1);
		void **allocator_ = (void **)zeroed_(1, 256), **mutex_ = (void **)zeroed_(1, 128);
		allocator_[1] = allocator_[2] = (void *)0x8000;
		make_(&swiptRoot, 0, 0, allocator_);
		if (!swiptRoot) return "the engine makes no memory pool";
		SWIPT_C(int (*)(void *, const void *), "pthread_mutex_init")(mutex_ + 1, 0);
		mutex_[0] = swiptRoot;
		allocator_[3] = mutex_;
		allocator_[4] = swiptRoot;
		((void (*)(void *))ready_)(swiptRoot);
		swiptDone = SWIPT_C(void *(*)(long), "dispatch_semaphore_create")(0);
	}
	swiptForget();
	void *pool_ = 0, *context_ = zeroed_(1, 4096);
	make_(&pool_, 0, 0, 0);
	if (!pool_) return "the engine makes no memory pool";
	((void (*)(void *, void *))init_)(context_, pool_);
	swiptService = (SwiptObject)[(SwiptObject)[swiptClass("GTMTLReplayService") alloc] initWithContext:context_];
	if (!swiptService) return "the engine does not start";
	id error_ = 0;
	if ([swiptService load:[swiptClass("NSURL") fileURLWithPath:swiptString(folder_)] error:&error_]) {
		swiptWatch((SwiptObject)swiptDevice(0));
		return "";
	}
	return swiptWords(error_, "the engine does not open the capture");
}

// swiptReplayFetch has the engine play up to calls and answer what textures and buffers hold
// then. Each request is ten numbers: 1 for a texture or 2 for a buffer, the object's number, the
// call, and for a texture the slice, the level, the depth, the plane, the width, the height and
// whether its samples are resolved; for a buffer the offset and the length. 3 asks for what the
// vertex function made for the last draw call before, where the fourth number is the largest factor
// that its patches are divided by, if it draws such, the fifth has the bits of what the factors are
// multiplied by, and the sixth is the way they are divided; and 4 for a picture of the pixels it reaches, or only of the lines around its
// triangles when the fourth number is 0.
extern "C" const char *swiptReplayFetch(const unsigned long *numbers_, unsigned long count_, const char *file_) {
	if (!swiptService) return "no capture is open";
	SwiptObject requests_ = (SwiptObject)[swiptClass("NSMutableArray") new];
	for (unsigned long index_ = 0; index_ < count_; index_++, numbers_ += 10) {
		const char *kinds_[] = {"GTReplayFetchTexture", "GTReplayFetchBuffer", "GTReplayFetchPostVertex", "GTReplayFetchWireframe"};
		SwiptObject request_ = (SwiptObject)[swiptClass(kinds_[numbers_[0] - 1]) new];
		[request_ setDispatchUID:numbers_[2]];
		if (numbers_[0] > 2) {
			if (numbers_[0] == 4) [request_ setSolid:numbers_[3] != 0];
			if (numbers_[0] == 3 && numbers_[3]) {
				unsigned bits_ = (unsigned)numbers_[4];
				__builtin_memcpy(&swiptScale, &bits_, 4);
				swiptDivide();
				swiptMost = numbers_[3];
				swiptPartition = numbers_[5];
			}
			[requests_ addObject:request_];
			continue;
		}
		[request_ setStreamRef:numbers_[1]];
		if (numbers_[0] == 1) {
			struct SwiptSize size_ = {numbers_[7], numbers_[8], 1};
			[request_ setSlice:(unsigned)numbers_[3]];
			[request_ setLevel:(unsigned)numbers_[4]];
			[request_ setDepth:(unsigned)numbers_[5]];
			[request_ setPlane:(unsigned)numbers_[6]];
			[request_ setSize:size_];
			[request_ setResolveMultisampleTexture:numbers_[9] != 0];
		} else {
			struct SwiptRange range_ = {numbers_[3], numbers_[4]};
			[request_ setRange:range_];
		}
		[requests_ addObject:request_];
	}
	SwiptObject batch_ = (SwiptObject)[swiptClass("GTReplayRequestBatch") new];
	[batch_ setRequests:requests_];
	if (swiptAnswer) [swiptAnswer release];
	swiptAnswer = 0;
	unsigned long asked_ = ++swiptAsked;
	swiptOpen = 0;
	[batch_ setCompletionHandler:^(id answer_) {
		if (asked_ != swiptAsked) return;
		swiptAnswer = (SwiptObject)[(SwiptObject)answer_ retain];
		SWIPT_C(long (*)(void *), "dispatch_semaphore_signal")(swiptDone);
	}];
	swiptAsks = true;
	[swiptService fetch:batch_];
	unsigned long long until_ = SWIPT_C(unsigned long long (*)(unsigned long long, long long), "dispatch_time")(0, 60000000000LL);
	bool late_ = SWIPT_C(long (*)(void *, unsigned long long), "dispatch_semaphore_wait")(swiptDone, until_);
	swiptAsks = false;
	swiptMost = 0;
	if (late_) swiptAsked++;
	for (unsigned long waited_ = 0; !late_ && swiptOpen > 0 && waited_ < 3000; waited_++) SWIPT_C(int (*)(unsigned), "usleep")(1000);
	const char *lost_ = swiptLost(late_ ? "the engine does not answer" : "");
	if (*lost_) return lost_;
	if (![swiptAnswer data]) return swiptWords([swiptAnswer error], "the engine answers nothing");
	if (!file_) return "";
	return [(SwiptObject)[swiptAnswer data] writeToFile:swiptString(file_) atomically:true] ? "" : "the answer is not written";
}

// swiptReplayPixel has the engine play from point to point and tells what one pixel of a texture is
// at each: a line with how many calls are made by then, the number of the texture's format and
// the pixel's bytes, or a - and what went wrong. The pictures stay in the app: they are large.
// request_ is one for swiptReplayFetch, and calls_ are for each point how many calls are made and
// the number the texture has then. The pixel is size_ bytes in a row and a column.
extern "C" const char *swiptReplayPixel(const unsigned long *request_, const unsigned long *calls_, unsigned long count_, unsigned long column_, unsigned long row_, unsigned long size_) {
	SwiptObject text_ = (SwiptObject)[swiptClass("NSMutableString") new];
	for (unsigned long index_ = 0; index_ < count_; index_++) {
		void *pool_ = SWIPT_C(void *(*)(void), "objc_autoreleasePoolPush")();
		unsigned long numbers_[10];
		for (unsigned long each_ = 0; each_ < 10; each_++) numbers_[each_] = request_[each_];
		numbers_[2] = calls_[2 * index_];
		numbers_[1] = calls_[2 * index_ + 1];
		const char *failure_ = swiptReplayFetch(numbers_, 1, 0);
		if (!*failure_) {
			SwiptObject parts_ = (SwiptObject)[swiptClass("NSKeyedUnarchiver") unarchiveObjectWithData:[swiptAnswer data]];
			SwiptObject info_ = (SwiptObject)[parts_ objectForKey:swiptString("info")], data_ = (SwiptObject)[parts_ objectForKey:swiptString("data")];
			if ([info_ length] < 80) {
				failure_ = "the engine answers nothing of the texture";
			} else {
				// These are where ReadReplayed finds them: the offset, the format and a row's length.
				const unsigned char *note_ = (const unsigned char *)[info_ bytes];
				unsigned long at_ = *(const unsigned *)(note_ + 24) + row_ * *(const unsigned *)(note_ + 64) + column_ * size_;
				if (at_ + size_ > [data_ length]) {
					failure_ = "the engine answers less than the texture has";
				} else {
					[text_ appendFormat:swiptString("%lu %u "), calls_[2 * index_], (unsigned)*(const unsigned short *)(note_ + 56)];
					for (unsigned long each_ = 0; each_ < size_; each_++) [text_ appendFormat:swiptString("%02x"), (unsigned)((const unsigned char *)[data_ bytes])[at_ + each_]];
					[text_ appendFormat:swiptString("\n")];
				}
			}
		}
		if (*failure_) [text_ appendFormat:swiptString("%lu - %@\n"), calls_[2 * index_], swiptString(failure_)];
		if (!swiptService) break;
		if (swiptAnswer) [swiptAnswer release];
		swiptAnswer = 0;
		SWIPT_C(void (*)(void *), "objc_autoreleasePoolPop")(pool_);
	}
	return [text_ UTF8String];
}

// The rest measures how long the GPU takes for each pass. Whoever makes a pass may have Metal
// note the time as its stages begin and end; the engine does not, so its passes are made here,
// with such notes added.

// Four samples are kept for each pass, 4096 in a buffer, which is as many as Metal has in one.
enum { swiptBuffersMost = 8, swiptPassesOfBuffer = 1024 };
// Of a pass of Metal 4 buffer_ is no longer its own once it is committed: committed_ counts the
// commits, and own_, begin_ and end_ are noted then.
struct SwiptPass { long kind_; SwiptObject buffer_; bool four_, own_; volatile bool told_; unsigned long committed_; id encoder_; double begin_, end_; };
struct SwiptPass *swiptPasses = 0;
unsigned long swiptPassCount = 0;
SwiptObject swiptSamples[swiptBuffersMost], swiptHeaps[swiptBuffersMost];
bool swiptMeasures = false;

SwiptMaker swiptMakeRender = 0, swiptMakeCompute = 0, swiptMakeBlit = 0;
SEL swiptComputeWith = 0, swiptBlitWith = 0;

bool swiptHas(const char *text_, const char *part_) { return text_ && SWIPT_C(const char *(*)(const char *, const char *), "strstr")(text_, part_); }

bool swiptInEngine(void) { return swiptHas(SWIPT_C(const char *(*)(void *), "dispatch_queue_get_label")(0), "gputools."); }

// swiptEngines tells whether it is the engine that is making a pass now, and not the app itself.
bool swiptEngines(void) { return swiptMeasures && swiptInEngine(); }

// swiptNoted adds the notes to a pass's descriptor.
void swiptNoted(id buffer_, long kind_, SwiptObject descriptor_) {
	if (!swiptEngines()) return;
	SwiptObject attachment_ = 0;
	for (unsigned long index_ = 0; index_ < 4 && !attachment_; index_++) {
		SwiptObject each_ = (SwiptObject)[(SwiptObject)[descriptor_ sampleBufferAttachments] objectAtIndexedSubscript:index_];
		if (![each_ sampleBuffer]) attachment_ = each_;
	}
	if (!attachment_) return;
	unsigned long pass_ = __sync_fetch_and_add(&swiptPassCount, 1);
	if (pass_ >= swiptBuffersMost * swiptPassesOfBuffer || !swiptSamples[pass_ / swiptPassesOfBuffer]) return;
	swiptPasses[pass_].kind_ = kind_;
	swiptPasses[pass_].four_ = false;
	swiptPasses[pass_].buffer_ = (SwiptObject)[(SwiptObject)buffer_ retain];
	unsigned long at_ = pass_ % swiptPassesOfBuffer * 4;
	[attachment_ setSampleBuffer:swiptSamples[pass_ / swiptPassesOfBuffer]];
	if (kind_ == 1) {
		[attachment_ setStartOfVertexSampleIndex:at_];
		[attachment_ setEndOfVertexSampleIndex:at_ + 1];
		[attachment_ setStartOfFragmentSampleIndex:at_ + 2];
		[attachment_ setEndOfFragmentSampleIndex:at_ + 3];
	} else {
		[attachment_ setStartOfEncoderSampleIndex:at_];
		[attachment_ setEndOfEncoderSampleIndex:at_ + 1];
	}
}

// The next functions have a shader tell what it does: see swiptReplayTrace. Its source is made by
// Swipt and writes notes into swiptRoom, a buffer it knows by its address on the GPU; and drawing
// is kept to one pixel, so that only that one tells. Metal's own logging is no way: a line costs
// the GPU some 10 µs, and after 15 ms it is taken for hanging.
// swiptTraces is true while the call is played.
bool swiptTraces = false;
// swiptStage is the one of drawing that tells, as Metal has it: 1 vertex, 2 fragment, 8 object and
// 16 mesh; and 0 is for a kernel.
unsigned long swiptStage = 0;
struct SwiptRect swiptPixel;
// SwiptNote is what the prelude of a followed shader writes: a kind and a number, a mark for the
// type, the way to the part of the value, and its bits. The first in the room holds their count.
struct SwiptNote { unsigned what_, mark_; unsigned long long path_; unsigned bits_[4]; };
const unsigned long swiptNotesMost = (1 << 14) - 1;
SwiptObject swiptRoom = 0, swiptRoomSet = 0;
typedef void (*SwiptScissor)(id, SEL, struct SwiptRect);
typedef void (*SwiptScissors)(id, SEL, const struct SwiptRect *, unsigned long);
// The first of each is of Metal's encoder, the second of Metal 4's.
SwiptScissor swiptCuts[2];
SwiptScissors swiptCutsMany[2];
SEL swiptCut = 0;

void swiptBlame(id error_) {
	if (!error_) return;
	SWIPT_C(int (*)(id), "objc_sync_enter")((id)swiptClass("GTMTLReplayService"));
	if (!swiptFault) swiptFault = (SwiptObject)[(SwiptObject)error_ retain];
	SWIPT_C(int (*)(id), "objc_sync_exit")((id)swiptClass("GTMTLReplayService"));
}
id swiptBuffer(id self_, SEL, id given_) {
	SwiptObject buffer_ = (SwiptObject)swiptMakeBuffer(self_, swiptBufferWith, given_ ? given_ : (id)[swiptClass("MTLCommandBufferDescriptor") new]);
	if (swiptAsks && swiptMine(self_)) [buffer_ addCompletedHandler:^(id done_) { swiptBlame([(SwiptObject)done_ error]); }];
	return buffer_;
}
id swiptBufferPlain(id self_, SEL selector_) { return swiptBuffer(self_, selector_, 0); }
bool swiptNarrows(id encoder_) { return swiptTraces && swiptPixel.width_ && swiptMine(encoder_); }
void swiptScissor(id self_, SEL selector_, struct SwiptRect rect_) { swiptCuts[0](self_, selector_, swiptNarrows(self_) ? swiptPixel : rect_); }
void swiptScissor4(id self_, SEL selector_, struct SwiptRect rect_) { swiptCuts[1](self_, selector_, swiptNarrows(self_) ? swiptPixel : rect_); }
void swiptScissorMany(id self_, SEL selector_, const struct SwiptRect *rects_, unsigned long count_) {
	if (swiptNarrows(self_)) return swiptCuts[0](self_, swiptCut, swiptPixel);
	swiptCutsMany[0](self_, selector_, rects_, count_);
}
void swiptScissorMany4(id self_, SEL selector_, const struct SwiptRect *rects_, unsigned long count_) {
	if (swiptNarrows(self_)) return swiptCuts[1](self_, swiptCut, swiptPixel);
	swiptCutsMany[1](self_, selector_, rects_, count_);
}
void swiptNarrow(id encoder_, bool four_);

id swiptRender(id self_, SEL selector_, id given_) {
	SwiptObject descriptor_ = (SwiptObject)[(SwiptObject)given_ copy];
	swiptNoted(self_, 1, descriptor_);
	id encoder_ = swiptMakeRender(self_, selector_, descriptor_);
	// The engine has passes of its own, also where a kernel is looked at, which is no stage of these.
	if (swiptTraces && swiptStage && swiptMine(self_)) [(SwiptObject)encoder_ useResource:swiptRoom usage:3 stages:swiptStage];
	swiptNarrow(encoder_, false);
	return encoder_;
}
id swiptCompute(id self_, SEL, id given_) {
	SwiptObject descriptor_ = (SwiptObject)(given_ ? [(SwiptObject)given_ copy] : [swiptClass("MTLComputePassDescriptor") new]);
	swiptNoted(self_, 2, descriptor_);
	id encoder_ = swiptMakeCompute(self_, swiptComputeWith, descriptor_);
	if (swiptTraces && swiptMine(self_)) [(SwiptObject)encoder_ useResource:swiptRoom usage:3];
	return encoder_;
}
id swiptComputePlain(id self_, SEL selector_) { return swiptCompute(self_, selector_, 0); }
id swiptComputeTyped(id self_, SEL selector_, unsigned long type_) {
	SwiptObject descriptor_ = (SwiptObject)[swiptClass("MTLComputePassDescriptor") new];
	[descriptor_ setDispatchType:type_];
	return swiptCompute(self_, selector_, descriptor_);
}
id swiptBlit(id self_, SEL, id given_) {
	SwiptObject descriptor_ = (SwiptObject)(given_ ? [(SwiptObject)given_ copy] : [swiptClass("MTLBlitPassDescriptor") new]);
	swiptNoted(self_, 3, descriptor_);
	return swiptMakeBlit(self_, swiptBlitWith, descriptor_);
}
id swiptBlitPlain(id self_, SEL selector_) { return swiptBlit(self_, selector_, 0); }

// Metal 4 has other classes for all of this. What the GPU may reach is told to the queue, which
// also tells of errors, and the times are written into a heap: before a pass (0) and after it
// (3) by its command buffer, which waits for what came before, and as its vertices begin (1) and
// are done (2) by a render pass itself.
typedef void (*SwiptCommit)(id, SEL, const id *, unsigned long, id);
typedef id (*SwiptMakerWith)(id, SEL, id, unsigned long);
typedef id (*SwiptMakerPlain)(id, SEL);
SwiptCommit swiptCommits = 0;
SwiptMakerWith swiptMakeRender4 = 0;
SwiptMakerPlain swiptMakeCompute4 = 0;
void (*swiptEnds[2])(id, SEL);
SEL swiptCommitWith = 0, swiptRenderWith4 = 0;
unsigned long swiptCommitCount = 0;

void swiptCommit(id self_, SEL, const id *buffers_, unsigned long count_, id options_) {
	if (!swiptAsks || !swiptMine(self_)) return swiptCommits(self_, swiptCommitWith, buffers_, count_, options_);
	if (swiptTraces && swiptRoomSet) [(SwiptObject)self_ addResidencySet:swiptRoomSet];
	unsigned long commit_ = __sync_add_and_fetch(&swiptCommitCount, 1), passes_ = swiptMeasures ? swiptPassCount : 0;
	if (passes_ > swiptBuffersMost * swiptPassesOfBuffer) passes_ = swiptBuffersMost * swiptPassesOfBuffer;
	for (unsigned long pass_ = 0; pass_ < passes_; pass_++) {
		struct SwiptPass *each_ = swiptPasses + pass_;
		if (!each_->four_ || each_->committed_) continue;
		for (unsigned long index_ = 0; index_ < count_; index_++) {
			if (each_->buffer_ != buffers_[index_]) continue;
			each_->committed_ = commit_;
			each_->own_ = swiptHas([(SwiptObject)[each_->buffer_ label] UTF8String], "com.apple.gputools.");
		}
	}
	if (!options_) options_ = [swiptClass("MTL4CommitOptions") new];
	unsigned long asked_ = swiptAsked;
	__sync_add_and_fetch(&swiptOpen, 1);
	[(SwiptObject)options_ addFeedbackHandler:^(id told_) {
		swiptBlame([(SwiptObject)told_ error]);
		for (unsigned long pass_ = 0; pass_ < passes_; pass_++) {
			struct SwiptPass *each_ = swiptPasses + pass_;
			if (!each_->four_ || each_->committed_ != commit_) continue;
			each_->begin_ = [(SwiptObject)told_ GPUStartTime];
			each_->end_ = [(SwiptObject)told_ GPUEndTime];
			each_->told_ = true;
		}
		if (asked_ == swiptAsked) __sync_sub_and_fetch(&swiptOpen, 1);
	}];
	swiptCommits(self_, swiptCommitWith, buffers_, count_, options_);
}
void swiptCommitPlain(id self_, SEL selector_, const id *buffers_, unsigned long count_) { swiptCommit(self_, selector_, buffers_, count_, 0); }

// swiptBegun notes the time before a pass, and answers the pass, or 0 when none is noted.
void swiptWatchEnd(id encoder_, bool renders_);
struct SwiptPass *swiptBegun(id buffer_, long kind_) {
	if (!swiptEngines()) return 0;
	unsigned long pass_ = __sync_fetch_and_add(&swiptPassCount, 1);
	if (pass_ >= swiptBuffersMost * swiptPassesOfBuffer || !swiptHeaps[pass_ / swiptPassesOfBuffer]) return 0;
	struct SwiptPass begun_ = {kind_, (SwiptObject)[(SwiptObject)buffer_ retain], true};
	swiptPasses[pass_] = begun_;
	[(SwiptObject)buffer_ writeTimestampIntoHeap:swiptHeaps[pass_ / swiptPassesOfBuffer] atIndex:pass_ % swiptPassesOfBuffer * 4];
	return swiptPasses + pass_;
}
id swiptRender4(id self_, SEL, id given_, unsigned long options_) {
	struct SwiptPass *pass_ = swiptBegun(self_, 1);
	id encoder_ = swiptMakeRender4(self_, swiptRenderWith4, given_, options_);
	if (pass_) {
		pass_->encoder_ = encoder_;
		swiptWatchEnd(encoder_, true);
		unsigned long at_ = pass_ - swiptPasses;
		[(SwiptObject)encoder_ writeTimestampWithGranularity:1 afterStage:1 intoHeap:swiptHeaps[at_ / swiptPassesOfBuffer] atIndex:at_ % swiptPassesOfBuffer * 4 + 1];
	}
	swiptNarrow(encoder_, true);
	return encoder_;
}
id swiptRenderPlain4(id self_, SEL selector_, id given_) { return swiptRender4(self_, selector_, given_, 0); }
id swiptCompute4(id self_, SEL selector_) {
	struct SwiptPass *pass_ = swiptBegun(self_, 2);
	id encoder_ = swiptMakeCompute4(self_, selector_);
	if (pass_) pass_->encoder_ = encoder_, swiptWatchEnd(encoder_, false);
	return encoder_;
}
void swiptEnded(id self_, SEL selector_, bool renders_) {
	struct SwiptPass *pass_ = 0;
	unsigned long count_ = swiptMeasures ? swiptPassCount : 0, at_ = 0;
	if (count_ > swiptBuffersMost * swiptPassesOfBuffer) count_ = swiptBuffersMost * swiptPassesOfBuffer;
	while (count_-- && !pass_) {
		if (swiptPasses[count_].four_ && swiptPasses[count_].encoder_ == self_) pass_ = swiptPasses + count_, at_ = count_;
	}
	if (!pass_) return swiptEnds[renders_](self_, selector_);
	pass_->encoder_ = 0;
	SwiptObject heap_ = swiptHeaps[at_ / swiptPassesOfBuffer];
	at_ = at_ % swiptPassesOfBuffer * 4;
	if (renders_) [(SwiptObject)self_ writeTimestampWithGranularity:1 afterStage:1 intoHeap:heap_ atIndex:at_ + 2];
	swiptEnds[renders_](self_, selector_);
	[pass_->buffer_ writeTimestampIntoHeap:heap_ atIndex:at_ + 3];
}
void swiptRenderEnds(id self_, SEL selector_) { swiptEnded(self_, selector_, true); }
void swiptComputeEnds(id self_, SEL selector_) { swiptEnded(self_, selector_, false); }

typedef id (*SwiptPipeline)(id, SEL, id, unsigned long, id *, id *);
typedef void (*SwiptMultiply)(id, SEL, float);
SwiptPipeline swiptMakePipeline = 0;
SwiptMultiply swiptMultiplies = 0;
id swiptPipeline(id self_, SEL selector_, id given_, unsigned long options_, id *told_, id *error_) {
	SwiptObject descriptor_ = (SwiptObject)given_;
	if (swiptMost && swiptInEngine() && swiptHas([(SwiptObject)[descriptor_ label] UTF8String], "PostTransformPipeline")) {
		descriptor_ = (SwiptObject)[descriptor_ copy];
		[descriptor_ setMaxTessellationFactor:swiptMost];
		[descriptor_ setTessellationFactorScaleEnabled:swiptScale != 0];
		[descriptor_ setTessellationPartitionMode:swiptPartition];
	}
	return swiptMakePipeline(self_, selector_, descriptor_, options_, told_, error_);
}
void swiptMultiply(id self_, SEL selector_, float by_) { swiptMultiplies(self_, selector_, swiptMost && swiptScale != 0 && swiptInEngine() ? swiptScale : by_); }

// Where the captured frames themselves have an app make a library, the engine makes it so each time
// it plays them, and forgets the source it was given. So it is given that once more: swiptOther is
// in place of what is swiptOwn, but for the blanks around it, of which the engine drops some.
SwiptObject swiptOwn = 0, swiptOther = 0;
typedef id (*SwiptLibrary)(id, SEL, id, id, id *);
typedef id (*SwiptLibraryOf)(id, SEL, id, id *);
SwiptLibrary swiptMakeLibrary = 0;
SwiptLibraryOf swiptMakeLibrary4 = 0;
id swiptTrimmed(id text_) {
	// A source may come with the zero that ends it.
	SwiptObject blanks_ = (SwiptObject)[(SwiptObject)[swiptClass("NSCharacterSet") whitespaceAndNewlineCharacterSet] mutableCopy];
	[blanks_ formUnionWithCharacterSet:[swiptClass("NSCharacterSet") controlCharacterSet]];
	return [(SwiptObject)text_ stringByTrimmingCharactersInSet:blanks_];
}
bool swiptIsOwn(id source_) { return swiptAsks && swiptOwn && swiptOther && source_ && [(SwiptObject)swiptTrimmed(source_) isEqual:swiptOwn]; }
id swiptLibrary(id self_, SEL selector_, id source_, id options_, id *error_) {
	return swiptMakeLibrary(self_, selector_, self_ == swiptGPU && swiptIsOwn(source_) ? swiptOther : source_, options_, error_);
}
id swiptLibrary4(id self_, SEL selector_, id given_, id *error_) {
	SwiptObject descriptor_ = (SwiptObject)given_;
	if (swiptMine(self_) && swiptIsOwn([descriptor_ source])) {
		descriptor_ = (SwiptObject)[descriptor_ copy];
		[descriptor_ setSource:swiptOther];
	}
	return swiptMakeLibrary4(self_, selector_, descriptor_, error_);
}

// swiptMakers are the functions above. LLDB refuses to give a function's address to a call as it
// is, but reads it from here.
void *swiptMakers[] = {(void *)swiptRender, (void *)swiptCompute, (void *)swiptBlit, (void *)swiptComputePlain, (void *)swiptComputeTyped, (void *)swiptBlitPlain, (void *)swiptBuffer, (void *)swiptBufferPlain, (void *)swiptScissor, (void *)swiptScissorMany,
	(void *)swiptCommit, (void *)swiptCommitPlain, (void *)swiptRender4, (void *)swiptRenderPlain4, (void *)swiptCompute4, (void *)swiptRenderEnds, (void *)swiptComputeEnds, (void *)swiptScissor4, (void *)swiptScissorMany4, (void *)swiptPipeline, (void *)swiptMultiply, (void *)swiptLibrary4, (void *)swiptLibrary};

SEL swiptSelector(const char *name_) { return SWIPT_C(SEL (*)(const char *), "sel_registerName")(name_); }
void *swiptReplaced(void *class_, const char *method_, unsigned long maker_) {
	void *found_ = SWIPT_C(void *(*)(void *, SEL), "class_getInstanceMethod")(class_, swiptSelector(method_));
	return found_ ? SWIPT_C(void *(*)(void *, void *), "method_setImplementation")(found_, swiptMakers[maker_]) : 0;
}

// swiptDivide leads the making of pipelines to swiptPipeline, and the factors' scale to swiptMultiply.
void swiptDivide(void) {
	SwiptObject device_ = (SwiptObject)swiptDevice(0);
	void *(*class_)(id) = SWIPT_C(void *(*)(id), "object_getClass");
	if (!swiptMakePipeline) swiptMakePipeline = (SwiptPipeline)swiptReplaced(class_(device_), "newRenderPipelineStateWithDescriptor:options:reflection:error:", 19);
	if (swiptScale == 0 || swiptMultiplies) return;
	// The class of encoders is known from one.
	SwiptObject form_ = (SwiptObject)[swiptClass("MTLTextureDescriptor") texture2DDescriptorWithPixelFormat:10 width:8 height:8 mipmapped:false];
	[form_ setUsage:4];
	SwiptObject pass_ = (SwiptObject)[swiptClass("MTLRenderPassDescriptor") new], queue_ = (SwiptObject)[device_ newCommandQueue];
	[(SwiptObject)[(SwiptObject)[pass_ colorAttachments] objectAtIndexedSubscript:0] setTexture:[device_ newTextureWithDescriptor:form_]];
	SwiptObject encoder_ = (SwiptObject)[(SwiptObject)[queue_ commandBuffer] renderCommandEncoderWithDescriptor:pass_];
	if (encoder_) swiptMultiplies = (SwiptMultiply)swiptReplaced(class_(encoder_), "setTessellationFactorScale:", 20);
	[encoder_ endEncoding];
}

// swiptNarrow keeps what an encoder draws to the pixel that is asked for.
void swiptNarrow(id encoder_, bool four_) {
	if (!encoder_ || !swiptNarrows(encoder_)) return;
	if (!swiptCuts[four_]) {
		void *class_ = SWIPT_C(void *(*)(id), "object_getClass")(encoder_);
		swiptCut = swiptSelector("setScissorRect:");
		swiptCuts[four_] = (SwiptScissor)swiptReplaced(class_, "setScissorRect:", four_ ? 17 : 8);
		swiptCutsMany[four_] = (SwiptScissors)swiptReplaced(class_, "setScissorRects:count:", four_ ? 18 : 9);
	}
	[(SwiptObject)encoder_ setScissorRect:swiptPixel];
}

// swiptReplayListen makes ready to read what shaders tell.
const char *swiptReplayListen(SwiptObject device_) {
	if (swiptRoom) return "";
	swiptRoom = (SwiptObject)[device_ newBufferWithLength:(swiptNotesMost + 1) * sizeof(struct SwiptNote) options:0];
	if (!swiptRoom) return "there is no memory for what the shader tells";
	if (swiptCommits) {
		id error_ = 0;
		swiptRoomSet = (SwiptObject)[device_ newResidencySetWithDescriptor:[swiptClass("MTLResidencySetDescriptor") new] error:&error_];
		[swiptRoomSet addAllocation:swiptRoom];
		[swiptRoomSet commit];
	}
	return "";
}

// swiptForget has the next capture replayed by another device, as this one's memory and numbers are
// taken. It stays: Metal's own never goes, so that nothing is known to keep one that it needs.
void swiptForget(void) {
	if (!swiptUsed) {
		swiptUsed = true;
		return;
	}
	for (unsigned long index_ = 0; index_ < swiptBuffersMost; index_++) {
		[swiptSamples[index_] release];
		[swiptHeaps[index_] release];
		swiptSamples[index_] = swiptHeaps[index_] = 0;
	}
	[swiptRoomSet release];
	[swiptRoom release];
	swiptRoomSet = swiptRoom = swiptGPU = 0;
}

// swiptWatch has swiptBuffer make the command buffers, and swiptCommit commit those of Metal 4.
void swiptWatch(SwiptObject device_) {
	if (swiptMakeBuffer) return;
	if ([device_ respondsToSelector:swiptSelector("newMTL4CommandQueue")]) {
		SwiptObject four_ = (SwiptObject)[device_ newMTL4CommandQueue];
		if (four_) {
			void *class_ = SWIPT_C(void *(*)(id), "object_getClass")(four_);
			swiptCommitWith = swiptSelector("commit:count:options:");
			swiptCommits = (SwiptCommit)swiptReplaced(class_, "commit:count:options:", 10);
			if (swiptCommits) swiptReplaced(class_, "commit:count:", 11);
			[four_ release];
		}
	}
	SwiptObject queue_ = (SwiptObject)[device_ newCommandQueue];
	void *class_ = SWIPT_C(void *(*)(id), "object_getClass")(queue_);
	[queue_ release];
	swiptBufferWith = swiptSelector("commandBufferWithDescriptor:");
	swiptMakeBuffer = (SwiptMaker)swiptReplaced(class_, "commandBufferWithDescriptor:", 6);
	if (!swiptMakeBuffer) return;
	swiptReplaced(class_, "commandBuffer", 7);
	swiptReplaced(class_, "commandBufferWithUnretainedReferences", 7);
}

// swiptBlamed tells an error of a command buffer. Those of Metal 4 have only numbers.
const char *swiptBlamed(SwiptObject error_) {
	const char *four_[] = {"", "it takes too long", "it is not allowed to", "it has no more memory", "it is gone", "it is no longer given to the app", "it failed inside"};
	bool known_ = swiptHas([(SwiptObject)[error_ domain] UTF8String], "MTL4") && [error_ code] > 0 && [error_ code] < 7;
	return known_ ? four_[[error_ code]] : swiptWords(error_, "");
}

// swiptLost answers what the GPU said when it gave work up, or else the failure given. Then the
// engine is started anew the next time.
const char *swiptLost(const char *failure_) {
	SWIPT_C(int (*)(id), "objc_sync_enter")((id)swiptClass("GTMTLReplayService"));
	if (swiptFault) {
		failure_ = [(SwiptObject)[swiptClass("NSString") stringWithFormat:swiptString("the GPU gave the work up: %@"), swiptString(swiptBlamed(swiptFault))] UTF8String];
		swiptFault = 0;
		swiptService = 0;
	}
	SWIPT_C(int (*)(id), "objc_sync_exit")((id)swiptClass("GTMTLReplayService"));
	return failure_;
}

// swiptRefused answers what the engine says is wrong with a source.
const char *swiptRefused(SwiptObject answer_) {
	SwiptObject results_ = (SwiptObject)([answer_ data] ? [swiptClass("NSKeyedUnarchiver") unarchiveObjectWithData:[answer_ data]] : 0);
	if (![results_ isKindOfClass:(id)swiptClass("NSArray")]) results_ = (SwiptObject)(results_ ? [swiptClass("NSArray") arrayWithObject:results_] : 0);
	for (unsigned long index_ = 0; index_ < [results_ count]; index_++) {
		SwiptObject result_ = (SwiptObject)[results_ objectAtIndex:index_];
		if ([result_ respondsToSelector:swiptSelector("error")] && [result_ error]) return swiptWords([result_ error], "");
	}
	return swiptWords([answer_ error], "");
}

// swiptWatchLibraries has the GPU make its libraries with swiptLibrary, and the compilers of Metal 4
// with swiptLibrary4.
void swiptWatchLibraries(SwiptObject device_) {
	if (!swiptMakeLibrary) swiptMakeLibrary = (SwiptLibrary)swiptReplaced(SWIPT_C(void *(*)(id), "object_getClass")(device_), "newLibraryWithSource:options:error:", 22);
	if (swiptMakeLibrary4 || !swiptCommits) return;
	id error_ = 0;
	SwiptObject compiler_ = (SwiptObject)[device_ newCompilerWithDescriptor:[swiptClass("MTL4CompilerDescriptor") new] error:&error_];
	if (compiler_) swiptMakeLibrary4 = (SwiptLibraryOf)swiptReplaced(SWIPT_C(void *(*)(id), "object_getClass")(compiler_), "newLibraryWithDescriptor:error:", 21);
	[compiler_ release];
}

// swiptReplayUpdate has the engine make a library of the capture anew, and the pipelines with it,
// from the source in a file. The file own_ has the app's own source, if that is known. With listens_
// it is one that writes notes.
extern "C" const char *swiptReplayUpdate(unsigned long library_, unsigned long calls_, const char *file_, const char *own_, bool listens_) {
	if (!swiptService) return "no capture is open";
	const char *failure_ = listens_ ? swiptReplayListen((SwiptObject)swiptDevice(0)) : "";
	if (*failure_) return failure_;
	id error_ = 0;
	SwiptObject source_ = (SwiptObject)[swiptClass("NSString") stringWithContentsOfFile:swiptString(file_) encoding:4 error:&error_];
	if (!source_) return swiptWords(error_, "the source is not there");
	if (listens_) source_ = (SwiptObject)[source_ stringByReplacingOccurrencesOfString:swiptString("SWIPT_ADDRESS") withString:[swiptClass("NSString") stringWithFormat:swiptString("0x%llxul"), [swiptRoom gpuAddress]]];
	swiptOwn = *own_ ? (SwiptObject)[(SwiptObject)swiptTrimmed([swiptClass("NSString") stringWithContentsOfFile:swiptString(own_) encoding:4 error:&error_]) retain] : 0;
	swiptOther = (SwiptObject)[source_ retain];
	swiptWatchLibraries((SwiptObject)swiptDevice(0));
	SwiptObject request_ = (SwiptObject)[swiptClass("GTReplayUpdateLibrary") new], requests_ = (SwiptObject)[swiptClass("NSMutableArray") new], batch_ = (SwiptObject)[swiptClass("GTReplayRequestBatch") new];
	[request_ setStreamRef:library_];
	[request_ setDispatchUID:calls_];
	[request_ setShaderSource:source_];
	[requests_ addObject:request_];
	[batch_ setRequests:requests_];
	void *done_ = SWIPT_C(void *(*)(long), "dispatch_semaphore_create")(0);
	__block SwiptObject given_ = 0;
	[batch_ setCompletionHandler:^(id answer_) {
		given_ = (SwiptObject)[(SwiptObject)answer_ retain];
		SWIPT_C(long (*)(void *), "dispatch_semaphore_signal")(done_);
	}];
	[swiptService update:batch_];
	unsigned long long until_ = SWIPT_C(unsigned long long (*)(unsigned long long, long long), "dispatch_time")(0, 60000000000LL);
	bool late_ = SWIPT_C(long (*)(void *, unsigned long long), "dispatch_semaphore_wait")(done_, until_);
	return late_ ? "the engine does not answer" : swiptRefused(given_);
}

const char *swiptTimes(SwiptObject device_, unsigned long passes_);
const char *swiptTimes4(SwiptObject device_, unsigned long buffers_);

// swiptReplayTrace plays one call and answers the notes its shader wrote. wanted_ is a request for
// swiptReplayFetch of something that the call changes, or the engine might not play it. Each note is
// a line: e, l or r with a number for a function that begins, one that ends and a place that is come
// to; and v with a number, the way, the mark and the bits of a value. stage_ is a swiptStage: for a
// fragment function only the pixel is drawn. The shader writes up to most_ notes, for which swiptRoom
// has the room, and then there is a line that says cut. Where it runs more than once the call is
// played for each run, for the last ones if there are many; and a first line tells how many are
// earlier.
extern "C" const char *swiptReplayTrace(const unsigned long *wanted_, unsigned long call_, unsigned long x_, unsigned long y_, unsigned long stage_, unsigned long most_) {
	SwiptObject text_ = (SwiptObject)[swiptClass("NSMutableString") new];
	const char *failure_ = swiptRoom && most_ <= swiptNotesMost ? swiptTimes((SwiptObject)swiptDevice(0), 1) : "no shader is made to tell so much";
	unsigned *head_ = (unsigned *)[swiptRoom contents];
	const struct SwiptNote *notes_ = (const struct SwiptNote *)head_ + 1;
	const unsigned most_runs_ = 16;
	for (unsigned run_ = 0, runs_ = 1; run_ < runs_ && !*failure_; run_++) {
		unsigned long request_[10];
		for (unsigned long each_ = 0; each_ < 10; each_++) request_[each_] = wanted_[each_];
		request_[2] = call_;
		failure_ = swiptReplayFetch(request_, 1, 0);
		if (*failure_) break;
		head_[0] = head_[2] = 0;
		head_[1] = run_;
		swiptPixel.x_ = x_, swiptPixel.y_ = y_, swiptPixel.width_ = swiptPixel.height_ = stage_ == 2 ? 1 : 0;
		swiptStage = stage_;
		swiptTraces = true;
		request_[2] = call_ + 1;
		failure_ = swiptReplayFetch(request_, 1, 0);
		swiptTraces = false;
		if (*failure_) break;
		if (run_ == 0) {
			runs_ = head_[2];
			if (runs_ > most_runs_) {
				[text_ appendFormat:swiptString("earlier %u\n"), runs_ - most_runs_];
				run_ = runs_ - most_runs_ - 1;
				continue;
			}
		}
		for (unsigned long index_ = 0; index_ < *head_ && index_ < most_; index_++) {
			const struct SwiptNote *note_ = notes_ + index_;
			unsigned number_ = note_->what_ & 0xfffffff, what_ = note_->what_ >> 28;
			if (what_ < 3) {
				[text_ appendFormat:swiptString("%c%u\n"), "elr"[what_], number_];
			} else {
				[text_ appendFormat:swiptString("v%u %llx %u %x %x %x %x\n"), number_, note_->path_, note_->mark_, note_->bits_[0], note_->bits_[1], note_->bits_[2], note_->bits_[3]];
			}
		}
		if (*head_ >= most_) [text_ appendFormat:swiptString("cut\n")];
	}
	if (*failure_) [text_ appendFormat:swiptString("\nerror %@"), swiptString(failure_)];
	return [text_ UTF8String];
}

// swiptTimes makes ready to note the times of so many passes, and answers what is in the way.
const char *swiptTimes(SwiptObject device_, unsigned long passes_) {
	unsigned long buffers_ = (passes_ + swiptPassesOfBuffer - 1) / swiptPassesOfBuffer;
	if (buffers_ > swiptBuffersMost) buffers_ = swiptBuffersMost;
	if (!buffers_) buffers_ = 1;
	// A capture with more passes than those before needs more buffers.
	if (!swiptSamples[buffers_ - 1]) {
		SwiptObject sets_ = (SwiptObject)[device_ counterSets], times_ = 0;
		for (unsigned long index_ = 0; index_ < [sets_ count]; index_++) {
			SwiptObject set_ = (SwiptObject)[sets_ objectAtIndex:index_];
			if ([(SwiptObject)[set_ name] isEqual:swiptString("timestamp")]) times_ = set_;
		}
		if (!times_ || ![device_ supportsCounterSampling:0]) return "this GPU tells no times of passes";
		for (unsigned long index_ = 0; index_ < buffers_; index_++) {
			if (swiptSamples[index_]) continue;
			SwiptObject descriptor_ = (SwiptObject)[swiptClass("MTLCounterSampleBufferDescriptor") new];
			[descriptor_ setCounterSet:times_];
			[descriptor_ setSampleCount:swiptPassesOfBuffer * 4];
			[descriptor_ setStorageMode:0];
			id error_ = 0;
			swiptSamples[index_] = (SwiptObject)[device_ newCounterSampleBufferWithDescriptor:descriptor_ error:&error_];
			if (!swiptSamples[index_]) return swiptWords(error_, "this GPU keeps no times of passes");
		}
	}
	if (!swiptPasses) {
		swiptPasses = SWIPT_C(struct SwiptPass *(*)(unsigned long, unsigned long), "calloc")(swiptBuffersMost * swiptPassesOfBuffer, sizeof(struct SwiptPass));
		SwiptObject queue_ = (SwiptObject)[device_ newCommandQueue];
		void *class_ = SWIPT_C(void *(*)(id), "object_getClass")([queue_ commandBuffer]);
		[queue_ release];
		swiptComputeWith = swiptSelector("computeCommandEncoderWithDescriptor:");
		swiptBlitWith = swiptSelector("blitCommandEncoderWithDescriptor:");
		swiptMakeRender = (SwiptMaker)swiptReplaced(class_, "renderCommandEncoderWithDescriptor:", 0);
		swiptMakeCompute = (SwiptMaker)swiptReplaced(class_, "computeCommandEncoderWithDescriptor:", 1);
		swiptMakeBlit = (SwiptMaker)swiptReplaced(class_, "blitCommandEncoderWithDescriptor:", 2);
		if (swiptMakeCompute) {
			swiptReplaced(class_, "computeCommandEncoder", 3);
			swiptReplaced(class_, "computeCommandEncoderWithDispatchType:", 4);
		}
		if (swiptMakeBlit) swiptReplaced(class_, "blitCommandEncoder", 5);
	}
	return swiptCommits ? swiptTimes4(device_, buffers_) : "";
}

// swiptTimes4 does the same for Metal 4.
const char *swiptTimes4(SwiptObject device_, unsigned long buffers_) {
	for (unsigned long index_ = 0; index_ < buffers_; index_++) {
		if (swiptHeaps[index_]) continue;
		SwiptObject descriptor_ = (SwiptObject)[swiptClass("MTL4CounterHeapDescriptor") new];
		[descriptor_ setType:1];
		[descriptor_ setCount:swiptPassesOfBuffer * 4];
		id error_ = 0;
		swiptHeaps[index_] = (SwiptObject)[device_ newCounterHeapWithDescriptor:descriptor_ error:&error_];
		if (!swiptHeaps[index_]) return swiptWords(error_, "this GPU keeps no times of Metal 4's passes");
	}
	if (swiptMakeRender4) return "";
	SwiptObject buffer_ = (SwiptObject)[device_ newCommandBuffer];
	void *class_ = SWIPT_C(void *(*)(id), "object_getClass")(buffer_);
	swiptRenderWith4 = swiptSelector("renderCommandEncoderWithDescriptor:options:");
	swiptMakeRender4 = (SwiptMakerWith)swiptReplaced(class_, "renderCommandEncoderWithDescriptor:options:", 12);
	if (swiptMakeRender4) swiptReplaced(class_, "renderCommandEncoderWithDescriptor:", 13);
	swiptMakeCompute4 = (SwiptMakerPlain)swiptReplaced(class_, "computeCommandEncoder", 14);
	[buffer_ release];
	return swiptMakeRender4 && swiptMakeCompute4 ? "" : "Metal 4 makes its passes in a way that is not known";
}

// swiptWatchEnd leads the end of a pass to swiptEnded, once an encoder is there to tell its class.
void swiptWatchEnd(id encoder_, bool renders_) {
	if (!swiptEnds[renders_] && encoder_) swiptEnds[renders_] = (void (*)(id, SEL))swiptReplaced(SWIPT_C(void *(*)(id), "object_getClass")(encoder_), "endEncoding", renders_ ? 15 : 16);
}

// swiptTell writes a line for each pass that was noted since swiptPassCount was 0.
void swiptTell(SwiptObject text_, unsigned long round_) {
	unsigned long count_ = swiptPassCount;
	if (count_ > swiptBuffersMost * swiptPassesOfBuffer) count_ = swiptBuffersMost * swiptPassesOfBuffer;
	const double unit_ = swiptCommits ? 1e9 / [(SwiptObject)swiptDevice(0) queryTimestampFrequency] : 1;
	for (unsigned long buffer_ = 0; buffer_ * swiptPassesOfBuffer < count_ && swiptSamples[buffer_]; buffer_++) {
		unsigned long passes_ = count_ - buffer_ * swiptPassesOfBuffer;
		if (passes_ > swiptPassesOfBuffer) passes_ = swiptPassesOfBuffer;
		struct SwiptRange range_ = {0, passes_ * 4};
		const unsigned long long *times_ = (const unsigned long long *)[(SwiptObject)[swiptSamples[buffer_] resolveCounterRange:range_] bytes];
		const unsigned long long *times4_ = 0;
		for (unsigned long index_ = 0; index_ < passes_ && times_; index_++, times_ += 4) {
			struct SwiptPass *pass_ = swiptPasses + buffer_ * swiptPassesOfBuffer + index_;
			if (pass_->four_) {
				// What the queue tells of a commit comes when it is done, and maybe a little later.
				for (unsigned long waited_ = 0; pass_->committed_ && !pass_->told_ && waited_ < 1000; waited_++) SWIPT_C(int (*)(unsigned), "usleep")(1000);
				if (!times4_) times4_ = (const unsigned long long *)[(SwiptObject)[swiptHeaps[buffer_] resolveCounterRange:range_] bytes];
				if (!pass_->own_ && pass_->told_ && times4_) {
					const unsigned long long *each_ = times4_ + index_ * 4;
					// The vertices may be done before what comes earlier is, and the pixels wait for both.
					unsigned long long told_[4];
					for (unsigned long which_ = 0; which_ < 4; which_++) told_[which_] = (unsigned long long)(each_[which_] * unit_);
					bool renders_ = pass_->kind_ == 1;
					[text_ appendFormat:swiptString("%lu %ld %.9f %.9f %llu %llu"), round_, pass_->kind_, pass_->begin_, pass_->end_, told_[renders_ ? 1 : 0], told_[renders_ ? 2 : 3]];
					if (renders_) [text_ appendFormat:swiptString(" %llu %llu"), told_[told_[2] > told_[0] ? 2 : 0], told_[3]];
					[text_ appendFormat:swiptString("\n")];
				}
				[pass_->buffer_ release];
				pass_->buffer_ = 0;
				continue;
			}
			const char *label_ = [(SwiptObject)[pass_->buffer_ label] UTF8String];
			// The engine's own work, to put everything back as it was, is not the app's.
			bool own_ = label_ && SWIPT_C(const char *(*)(const char *, const char *), "strstr")(label_, "com.apple.gputools.");
			if (!own_) {
				[text_ appendFormat:swiptString("%lu %ld %.9f %.9f %llu %llu"), round_, pass_->kind_, [pass_->buffer_ GPUStartTime], [pass_->buffer_ GPUEndTime], times_[0], times_[1]];
				if (pass_->kind_ == 1) [text_ appendFormat:swiptString(" %llu %llu"), times_[2], times_[3]];
				[text_ appendFormat:swiptString("\n")];
			}
			[pass_->buffer_ release];
			pass_->buffer_ = 0;
		}
	}
}

// swiptReplayTime plays everything several times and tells for each pass when its stages began
// and ended: a line with the round, the kind, the command buffer's begin and end in seconds, and
// the two or four times in the GPU's own units, all parted by blanks. The first line tells how
// the GPU's time goes with the clock's: twice a time of each. There are two requests: first_ for
// something that is there from the beginning, as the engine takes no notice of one for what is not
// made yet, and wanted_ for something that is changed late, as it need not play for another.
extern "C" const char *swiptReplayTime(const unsigned long *first_, const unsigned long *wanted_, unsigned long rounds_, unsigned long passes_) {
	SwiptObject text_ = (SwiptObject)[swiptClass("NSMutableString") new];
	const char *failure_ = swiptTimes((SwiptObject)swiptDevice(0), passes_);
	for (unsigned long round_ = 0; round_ < rounds_ && !*failure_; round_++) {
		// Back to the beginning, then through all of it.
		failure_ = swiptReplayFetch(first_, 1, 0);
		swiptPassCount = 0;
		if (*failure_) break;
		swiptMeasures = true;
		failure_ = swiptReplayFetch(wanted_, 1, 0);
		swiptMeasures = false;
		if (!*failure_) swiptTell(text_, round_);
	}
	if (*failure_) [text_ appendFormat:swiptString("error %@"), swiptString(failure_)];
	return [text_ UTF8String];
}

// swiptReplayCosts plays from point to point and tells how long the GPU takes from each to the
// next, as swiptReplayTime does, with how many calls are made in place of the round. In the
// middle of a pass the engine ends it and goes on with another that loads what the first stored,
// so that every draw call has a pass of its own. wanted_ is a request for something that the pass
// changes. A line that says next tells that the engine went
// back, for one more round.
extern "C" const char *swiptReplayCosts(const unsigned long *wanted_, const unsigned long *calls_, unsigned long count_, unsigned long passes_) {
	SwiptObject text_ = (SwiptObject)[swiptClass("NSMutableString") new];
	const char *failure_ = swiptTimes((SwiptObject)swiptDevice(0), passes_);
	for (unsigned long index_ = 0; index_ < count_ && !*failure_; index_++) {
		unsigned long request_[10];
		for (unsigned long each_ = 0; each_ < 10; each_++) request_[each_] = wanted_[each_];
		request_[2] = calls_[index_];
		if (index_ && calls_[index_] <= calls_[index_ - 1]) [text_ appendFormat:swiptString("next\n")];
		swiptPassCount = 0;
		swiptMeasures = true;
		failure_ = swiptReplayFetch(request_, 1, 0);
		swiptMeasures = false;
		if (!*failure_) swiptTell(text_, calls_[index_]);
	}
	if (*failure_) [text_ appendFormat:swiptString("error %@"), swiptString(failure_)];
	return [text_ UTF8String];
}
