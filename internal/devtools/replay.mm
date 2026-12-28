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
- (id)error;
- (const void *)bytes;
- (bool)writeToFile:(id)path_ atomically:(bool)whole_;
- (id)name;
- (id)label;
// GPUToolsReplay
- (id)initWithContext:(void *)context_;
- (bool)load:(id)url_ error:(id *)error_;
- (id)fetch:(id)batch_;
- (void)setCompletionHandler:(void (^)(id))handler_;
- (void)setRequests:(id)requests_;
- (void)setStreamRef:(unsigned long)number_;
- (void)setDispatchUID:(unsigned long)call_;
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
@end
typedef id<SwiptAny> SwiptObject;

SwiptObject swiptClass(const char *name_) { return (SwiptObject)SWIPT_C(id (*)(const char *), "objc_getClass")(name_); }
SwiptObject swiptString(const char *text_) { return (SwiptObject)[swiptClass("NSString") stringWithUTF8String:text_]; }
const char *swiptWords(id error_, const char *otherwise_) {
	return error_ ? [(SwiptObject)[(SwiptObject)error_ localizedDescription] UTF8String] : otherwise_;
}

// swiptDevice answers the GPU. In an app that was started for captures Metal hands out a device
// that records what it is told, around the one that does it. The engine is not made for that and
// crashes, so it is given this one: the function it chooses its device with is led here, which
// is given the capture and takes no notice of it.
extern "C" id swiptDevice(void *) {
	SwiptObject device_ = (SwiptObject)SWIPT_C(id (*)(void), "MTLCreateSystemDefaultDevice")();
	while (device_ && SWIPT_C(const char *(*)(const char *, const char *), "strstr")(SWIPT_C(const char *(*)(id), "object_getClassName")(device_), "Capture") && [device_ baseObject]) device_ = (SwiptObject)[device_ baseObject];
	return [device_ retain];
}
void *swiptDeviceFrom[] = {(void *)swiptDevice};
// swiptDeviceAt tells where that is, and nothing when Metal hands out the bare one.
extern "C" unsigned long swiptDeviceAt(void) {
	id given_ = SWIPT_C(id (*)(void), "MTLCreateSystemDefaultDevice")();
	return swiptDevice(0) == given_ ? 0 : (unsigned long)swiptDeviceFrom[0];
}

SwiptObject swiptService = 0;
void *swiptDone = 0;
SwiptObject swiptAnswer = 0;
// swiptAsked counts the requests: an answer that comes after its request was given up is not
// taken for the next one's.
unsigned long swiptAsked = 0;

// swiptReplayLoad opens a capture in the app's folder. The engine leaves it to its host to make
// the root of its memory pools; pools_, ready_ and init_ are functions of the engine.
extern "C" const char *swiptReplayLoad(const char *folder_, unsigned long pools_, unsigned long ready_, unsigned long init_) {
	if (!swiptService) {
		int (*set_)(const char *, const char *, int) = SWIPT_C(int (*)(const char *, const char *, int), "setenv");
		// By default it asks for a kind of queue that only Apple's own apps are given.
		set_("MTLREPLAYER_LOCK_PARAM_BUFFER_SIZE_TO_MAX", "0", 1);
		// It also wants the buffers where they were for the GPU. In the app that was captured they
		// still are, so there it has to put new ones elsewhere and to correct what points to them.
		if (swiptDeviceAt()) set_("MTLREPLAYER_ALLOW_BUFFER_PINNING", "0", 1);
		void *(*zeroed_)(unsigned long, unsigned long) = SWIPT_C(void *(*)(unsigned long, unsigned long), "calloc");
		int (*make_)(void **, void *, void *, void *) = (int (*)(void **, void *, void *, void *))pools_;
		void *root_ = 0, *pool_ = 0;
		void **allocator_ = (void **)zeroed_(1, 256), **mutex_ = (void **)zeroed_(1, 128);
		allocator_[1] = allocator_[2] = (void *)0x8000;
		make_(&root_, 0, 0, allocator_);
		if (!root_) return "the engine makes no memory pool";
		SWIPT_C(int (*)(void *, const void *), "pthread_mutex_init")(mutex_ + 1, 0);
		mutex_[0] = root_;
		allocator_[3] = mutex_;
		allocator_[4] = root_;
		((void (*)(void *))ready_)(root_);
		make_(&pool_, 0, 0, 0);
		if (!pool_) return "the engine makes no memory pool";
		void *context_ = zeroed_(1, 4096);
		((void (*)(void *, void *))init_)(context_, pool_);
		swiptService = (SwiptObject)[(SwiptObject)[swiptClass("GTMTLReplayService") alloc] initWithContext:context_];
		if (!swiptService) return "the engine does not start";
		swiptDone = SWIPT_C(void *(*)(long), "dispatch_semaphore_create")(0);
	}
	id error_ = 0;
	if ([swiptService load:[swiptClass("NSURL") fileURLWithPath:swiptString(folder_)] error:&error_]) return "";
	return swiptWords(error_, "the engine does not open the capture");
}

// swiptReplayFetch has the engine play up to calls and answer what textures and buffers hold
// then. Each request is ten numbers: 1 for a texture or 2 for a buffer, the object's number, the
// call, and for a texture the slice, the level, the depth, the plane, the width, the height and
// whether its samples are resolved; for a buffer the offset and the length.
extern "C" const char *swiptReplayFetch(const unsigned long *numbers_, unsigned long count_, const char *file_) {
	if (!swiptService) return "no capture is open";
	SwiptObject requests_ = (SwiptObject)[swiptClass("NSMutableArray") new];
	for (unsigned long index_ = 0; index_ < count_; index_++, numbers_ += 10) {
		SwiptObject request_ = (SwiptObject)[swiptClass(numbers_[0] == 1 ? "GTReplayFetchTexture" : "GTReplayFetchBuffer") new];
		[request_ setStreamRef:numbers_[1]];
		[request_ setDispatchUID:numbers_[2]];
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
	[batch_ setCompletionHandler:^(id answer_) {
		if (asked_ != swiptAsked) return;
		swiptAnswer = (SwiptObject)[(SwiptObject)answer_ retain];
		SWIPT_C(long (*)(void *), "dispatch_semaphore_signal")(swiptDone);
	}];
	[swiptService fetch:batch_];
	unsigned long long until_ = SWIPT_C(unsigned long long (*)(unsigned long long, long long), "dispatch_time")(0, 60000000000LL);
	if (SWIPT_C(long (*)(void *, unsigned long long), "dispatch_semaphore_wait")(swiptDone, until_)) {
		swiptAsked++;
		return "the engine does not answer";
	}
	if (![swiptAnswer data]) return swiptWords([swiptAnswer error], "the engine answers nothing");
	if (!file_) return "";
	return [(SwiptObject)[swiptAnswer data] writeToFile:swiptString(file_) atomically:true] ? "" : "the answer is not written";
}

// The rest measures how long the GPU takes for each pass. Whoever makes a pass may have Metal
// note the time as its stages begin and end; the engine does not, so its passes are made here,
// with such notes added.

// Four samples are kept for each pass, 4096 in a buffer, which is as many as Metal has in one.
enum { swiptBuffersMost = 8, swiptPassesOfBuffer = 1024 };
struct SwiptPass { long kind_; SwiptObject buffer_; };
struct SwiptPass *swiptPasses = 0;
unsigned long swiptPassCount = 0;
SwiptObject swiptSamples[swiptBuffersMost];
bool swiptMeasures = false;

typedef id (*SwiptMaker)(id, SEL, id);
SwiptMaker swiptMakeRender = 0, swiptMakeCompute = 0, swiptMakeBlit = 0;
SEL swiptComputeWith = 0, swiptBlitWith = 0;

// swiptNoted adds the notes to a pass's descriptor, for the passes that the engine makes: the
// app itself may go on drawing in other threads.
void swiptNoted(id buffer_, long kind_, SwiptObject descriptor_) {
	if (!swiptMeasures) return;
	const char *queue_ = SWIPT_C(const char *(*)(void *), "dispatch_queue_get_label")(0);
	if (!queue_ || !SWIPT_C(const char *(*)(const char *, const char *), "strstr")(queue_, "gputools.")) return;
	SwiptObject attachment_ = 0;
	for (unsigned long index_ = 0; index_ < 4 && !attachment_; index_++) {
		SwiptObject each_ = (SwiptObject)[(SwiptObject)[descriptor_ sampleBufferAttachments] objectAtIndexedSubscript:index_];
		if (![each_ sampleBuffer]) attachment_ = each_;
	}
	if (!attachment_) return;
	unsigned long pass_ = __sync_fetch_and_add(&swiptPassCount, 1);
	if (pass_ >= swiptBuffersMost * swiptPassesOfBuffer || !swiptSamples[pass_ / swiptPassesOfBuffer]) return;
	swiptPasses[pass_].kind_ = kind_;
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

id swiptRender(id self_, SEL selector_, id given_) {
	SwiptObject descriptor_ = (SwiptObject)[(SwiptObject)given_ copy];
	swiptNoted(self_, 1, descriptor_);
	return swiptMakeRender(self_, selector_, descriptor_);
}
id swiptCompute(id self_, SEL, id given_) {
	SwiptObject descriptor_ = (SwiptObject)(given_ ? [(SwiptObject)given_ copy] : [swiptClass("MTLComputePassDescriptor") new]);
	swiptNoted(self_, 2, descriptor_);
	return swiptMakeCompute(self_, swiptComputeWith, descriptor_);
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

// swiptMakers are the functions above. LLDB refuses to give a function's address to a call as it
// is, but reads it from here.
void *swiptMakers[] = {(void *)swiptRender, (void *)swiptCompute, (void *)swiptBlit, (void *)swiptComputePlain, (void *)swiptComputeTyped, (void *)swiptBlitPlain};

SEL swiptSelector(const char *name_) { return SWIPT_C(SEL (*)(const char *), "sel_registerName")(name_); }
void *swiptReplaced(void *class_, const char *method_, unsigned long maker_) {
	void *found_ = SWIPT_C(void *(*)(void *, SEL), "class_getInstanceMethod")(class_, swiptSelector(method_));
	return found_ ? SWIPT_C(void *(*)(void *, void *), "method_setImplementation")(found_, swiptMakers[maker_]) : 0;
}

// swiptReplayTime plays everything several times and tells for each pass when its stages began
// and ended: a line with the round, the kind, the command buffer's begin and end in seconds, and
// the two or four times in the GPU's own units, all parted by blanks. The first line tells how
// the GPU's time goes with the clock's: twice a time of each. object_ is any texture (1) or
// buffer (2) of the capture, and last_ its last call.
extern "C" const char *swiptReplayTime(unsigned long kind_, unsigned long object_, unsigned long last_, unsigned long rounds_, unsigned long passes_) {
	SwiptObject device_ = (SwiptObject)swiptDevice(0);
	SwiptObject text_ = (SwiptObject)[swiptClass("NSMutableString") new];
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
		if (!times_ || ![device_ supportsCounterSampling:0]) return "error this GPU tells no times of passes";
		for (unsigned long index_ = 0; index_ < buffers_; index_++) {
			if (swiptSamples[index_]) continue;
			SwiptObject descriptor_ = (SwiptObject)[swiptClass("MTLCounterSampleBufferDescriptor") new];
			[descriptor_ setCounterSet:times_];
			[descriptor_ setSampleCount:swiptPassesOfBuffer * 4];
			[descriptor_ setStorageMode:0];
			id error_ = 0;
			swiptSamples[index_] = (SwiptObject)[device_ newCounterSampleBufferWithDescriptor:descriptor_ error:&error_];
			if (!swiptSamples[index_]) {
				[text_ appendFormat:swiptString("error %@"), error_];
				return [text_ UTF8String];
			}
		}
	}
	if (!swiptPasses) {
		swiptPasses = SWIPT_C(struct SwiptPass *(*)(unsigned long, unsigned long), "calloc")(swiptBuffersMost * swiptPassesOfBuffer, sizeof(struct SwiptPass));
		void *class_ = SWIPT_C(void *(*)(id), "object_getClass")([(SwiptObject)[device_ newCommandQueue] commandBuffer]);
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
	for (unsigned long round_ = 0; round_ < rounds_; round_++) {
		// Back to the first call, then through all of them.
		unsigned long request_[10] = {kind_, object_, 0, 0, kind_ == 2 ? 4UL : 0UL, 0, 0, 1, 1, 0};
		const char *failure_ = swiptReplayFetch(request_, 1, 0);
		swiptPassCount = 0;
		if (!*failure_) {
			swiptMeasures = true;
			request_[2] = last_;
			failure_ = swiptReplayFetch(request_, 1, 0);
			swiptMeasures = false;
		}
		if (*failure_) {
			[text_ appendFormat:swiptString("error %s"), failure_];
			return [text_ UTF8String];
		}
		unsigned long count_ = swiptPassCount;
		if (count_ > swiptBuffersMost * swiptPassesOfBuffer) count_ = swiptBuffersMost * swiptPassesOfBuffer;
		for (unsigned long buffer_ = 0; buffer_ * swiptPassesOfBuffer < count_ && swiptSamples[buffer_]; buffer_++) {
			unsigned long passes_ = count_ - buffer_ * swiptPassesOfBuffer;
			if (passes_ > swiptPassesOfBuffer) passes_ = swiptPassesOfBuffer;
			struct SwiptRange range_ = {0, passes_ * 4};
			const unsigned long long *times_ = (const unsigned long long *)[(SwiptObject)[swiptSamples[buffer_] resolveCounterRange:range_] bytes];
			for (unsigned long index_ = 0; index_ < passes_ && times_; index_++, times_ += 4) {
				struct SwiptPass *pass_ = swiptPasses + buffer_ * swiptPassesOfBuffer + index_;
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
	return [text_ UTF8String];
}
