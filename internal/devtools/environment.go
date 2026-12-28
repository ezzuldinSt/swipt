package devtools

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
)

// Environment is what Xcode's Environment Overrides change of an app while it is debugged: how
// it looks, and how big and bold its text is. An empty field is left as it is, and "system" is
// the device's own setting again. Only the app is changed, until it ends.
type Environment struct {
	Appearance string
	TextSize   string
	Bold       string
	Contrast   string
	Direction  string
}

const likeSystem = "system"

// An override is one of UIKit's traits: its class, the method that sets it, and its values.
type override struct {
	name, trait, setter string
	values              []overrideValue
}

type overrideValue struct{ name, code, told string }

// The text sizes in their order, with UIKit's names.
var textSizes = []overrideValue{
	{"xs", "XS", ""},
	{"s", "S", ""},
	{"m", "M", ""},
	{"l", "L", ""},
	{"xl", "XL", ""},
	{"xxl", "XXL", ""},
	{"xxxl", "XXXL", ""},
	{"ax1", "AccessibilityM", ""},
	{"ax2", "AccessibilityL", ""},
	{"ax3", "AccessibilityXL", ""},
	{"ax4", "AccessibilityXXL", ""},
	{"ax5", "AccessibilityXXXL", ""},
}

const textSizeName = "UICTContentSizeCategory"

var overrides = []override{
	{"appearance", "UITraitUserInterfaceStyle", "setUserInterfaceStyle:", []overrideValue{{"light", "1", "light"}, {"dark", "2", "dark"}}},
	{"text size", "UITraitPreferredContentSizeCategory", "setPreferredContentSizeCategory:", textSizes},
	{"bold text", "UITraitLegibilityWeight", "setLegibilityWeight:", []overrideValue{{"off", "0", "regular text"}, {"on", "1", "bold text"}}},
	{"contrast", "UITraitAccessibilityContrast", "setAccessibilityContrast:", []overrideValue{{"normal", "0", "normal contrast"}, {"high", "1", "high contrast"}}},
	{"direction", "UITraitLayoutDirection", "setLayoutDirection:", []overrideValue{{"leftToRight", "0", "left to right"}, {"rightToLeft", "1", "right to left"}}},
}

// TextSizes names the sizes a text can be given, from the smallest.
func TextSizes() []string {
	names := make([]string, len(textSizes))
	for index, size := range textSizes {
		names[index] = size.name
	}
	return names
}

// These go through the app's scenes. They are written for LLDB, which has no headers: each
// result is cast, and what is not an object is a long.
const (
	eachScene = `id scenes_ = (id)[(id)[(id)[(id)objc_getClass("UIApplication") sharedApplication] connectedScenes] allObjects]; ` +
		`char *told_ = (char *)[(id)[(id)objc_getClass("NSMutableData") dataWithLength:(unsigned long)2048] mutableBytes]; int length_ = 0; ` +
		`for (unsigned long index_ = 0; index_ < (unsigned long)[scenes_ count] && length_ < 1800; index_++) { ` +
		`id scene_ = (id)[scenes_ objectAtIndex:index_]; ` +
		`if (!(bool)[scene_ respondsToSelector:@selector(traitOverrides)]) continue; `
	endEach = `} (const char *)told_`
	// layOut has the scene's windows laid out anew, which is when they look at their traits.
	layOut = `id windows_ = (id)[scene_ windows]; for (unsigned long each_ = 0; each_ < (unsigned long)[windows_ count]; each_++) { ` +
		`id window_ = (id)[windows_ objectAtIndex:each_]; (void)[window_ setNeedsLayout]; (void)[(id)[(id)[window_ rootViewController] view] setNeedsLayout]; } `
	// wakeApp has the main thread's loop make a turn, in which the interface takes a change: an
	// app that nobody touches sleeps.
	wakeApp = `((void (*)(void *))CFRunLoopWakeUp)(((void *(*)(void))CFRunLoopGetMain)()); `
	// tellScenes tells in a line for each scene what its traits are.
	tellScenes = eachScene + `id now_ = (id)[scene_ traitCollection]; ` +
		`length_ += ((int (*)(char *, unsigned long, const char *, ...))snprintf)(told_ + length_, 2048 - length_, "%ld %s %ld %ld %ld\n", (long)[now_ userInterfaceStyle], (const char *)[(id)[now_ preferredContentSizeCategory] UTF8String], (long)[now_ legibilityWeight], (long)[now_ accessibilityContrast], (long)[now_ layoutDirection]); ` + endEach
	// appliesWithin is how long an app goes on for its interface to take a change. To ask for
	// the traits before that has UIKit apply them inside the call, where it fails.
	appliesWithin = 400 * time.Millisecond
)

// expression is what changes the traits of the app's scenes, and nothing when there is nothing
// to change.
func (e Environment) expression() (string, error) {
	var changes strings.Builder
	for index, given := range []string{e.Appearance, e.TextSize, e.Bold, e.Contrast, e.Direction} {
		if given == "" {
			continue
		}
		override := overrides[index]
		if given == likeSystem {
			changes.WriteString(`(void)[traits_ removeTrait:(id)objc_getClass("` + override.trait + `")]; `)
			continue
		}
		at := slices.IndexFunc(override.values, func(value overrideValue) bool { return value.name == given })
		if at < 0 {
			names := []string{likeSystem}
			for _, value := range override.values {
				names = append(names, value.name)
			}
			return "", E.New("the ", override.name, " is one of ", strings.Join(names, ", "))
		}
		value := "(long)" + override.values[at].code
		if index == 1 {
			value = `@"` + textSizeName + override.values[at].code + `"`
		}
		changes.WriteString("(void)[traits_ " + override.setter + value + "]; ")
	}
	if changes.Len() == 0 {
		return "", nil
	}
	return eachScene + `id traits_ = (id)[scene_ traitOverrides]; ` + changes.String() + layOut + `length_ += 1; told_[0] = 'x'; } ` + wakeApp + `(const char *)told_`, nil
}

// toldEnvironment puts what the app tells of its scenes in words.
func toldEnvironment(text string) (string, error) {
	var lines []string
	for line := range strings.Lines(text) {
		codes := strings.Fields(line)
		if len(codes) != len(overrides) {
			return "", E.New("the app answered ", strconv.Quote(text))
		}
		words := make([]string, 0, len(codes))
		for index, code := range codes {
			code = strings.TrimPrefix(code, textSizeName)
			word := overrides[index].name + " not told"
			for _, value := range overrides[index].values {
				if value.code != code {
					continue
				}
				if word = value.told; index == 1 {
					word = "text size " + value.name
				}
			}
			words = append(words, word)
		}
		if told := strings.Join(words, ", "); !slices.Contains(lines, told) {
			lines = append(lines, told)
		}
	}
	if len(lines) == 0 {
		return "", errNoScene
	}
	return strings.Join(lines, "\n"), nil
}

var errNoScene = E.New("the app has no window on the screen: bring it to the front and try again (this needs iOS 17 or later)")

// Override changes the app's environment and tells what it is then.
func (r *Run) Override(ctx context.Context, environment Environment) (string, error) {
	expression, err := environment.expression()
	if err != nil {
		return "", err
	}
	l, err := r.LLDB()
	if err != nil {
		return "", err
	}
	if !l.capturing.TryLock() {
		return "", E.New("a capture is being made or replayed")
	}
	defer l.capturing.Unlock()
	c := &gpuCapture{l: l, adapter: l.current()}
	running, release, err := c.borrow(ctx)
	if err != nil {
		return "", err
	}
	defer release()
	if running {
		// UIKit is changed between two turns of the main thread's loop, as the app does it.
		err = c.settle(ctx)
	} else if now, _ := c.adapter.State(); now.Stop != nil {
		defer func() {
			_, _ = c.ask(ctx, "thread select -t "+strconv.FormatInt(now.Stop.Thread, 10))
		}()
	}
	if err == nil {
		_, err = c.ask(ctx, "thread select 1")
	}
	if err != nil {
		return "", err
	}
	for _, command := range textCommand {
		if _, err = c.ask(ctx, command); err != nil {
			return "", err
		}
	}
	if expression != "" {
		changed, err := c.text(ctx, expression)
		if err != nil {
			return "", E.Cause(err, "change the app's environment")
		}
		if changed == "" {
			return "", errNoScene
		}
		if !running {
			return "changed as soon as the app goes on", nil
		}
		if err = c.pass(ctx, appliesWithin); err != nil {
			return "", err
		}
		if c.elsewhere {
			return "changed; the app stopped meanwhile", nil
		}
	}
	told, err := c.text(ctx, tellScenes)
	if err != nil {
		return "", E.Cause(err, "ask for the app's environment")
	}
	return toldEnvironment(told)
}
