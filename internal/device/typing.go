package device

import (
	"context"
	"strconv"
	"unicode/utf8"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/hid"
)

// typeLimit bounds the text of one Type call: at two events a key, a longer one holds the
// input queue from every other caller for seconds.
const typeLimit = 4000

// Typeable tells whether Type can press every character of the text: printable ASCII, a line
// break and a tab, which a US hardware keyboard has keys for.
func Typeable(text string) bool {
	_, err := typedKeys(text)
	return err == nil
}

// typedKeys plans the presses of a text: for each character the usages held together, Shift
// first. A line break is Return, whether written "\n", "\r\n" or "\r".
func typedKeys(text string) ([][]uint8, error) {
	if !utf8.ValidString(text) {
		return nil, E.New("the text is not valid UTF-8")
	}
	keys := make([][]uint8, 0, len(text))
	position := 0
	afterReturn := false
	for _, character := range text {
		position++
		wasReturn := afterReturn
		afterReturn = false
		switch character {
		case '\r':
			afterReturn = true
			keys = append(keys, []uint8{usageReturn})
			continue
		case '\n':
			if !wasReturn {
				keys = append(keys, []uint8{usageReturn})
			}
			continue
		case '\t':
			keys = append(keys, []uint8{usageTab})
			continue
		}
		if character < utf8.RuneSelf {
			if stroke, found := asciiKeystrokes[byte(character)]; found {
				if stroke.shift {
					keys = append(keys, []uint8{usageLeftShift, stroke.usage})
				} else {
					keys = append(keys, []uint8{stroke.usage})
				}
				continue
			}
		}
		return nil, E.New("the keyboard has no key for ", strconv.QuoteRune(character), ", character ", position, " of the text: it types printable ASCII, line breaks and tabs")
	}
	if len(keys) > typeLimit {
		return nil, E.New("the text has ", len(keys), " characters; at most ", typeLimit, " are typed in one call")
	}
	return keys, nil
}

// Type presses the keys of a text on the device's hardware keyboard, one after another, into
// whatever has the keyboard's focus. iOS reads a hardware keyboard by the active keyboard
// language, so the characters come out as written only while that is a Latin one.
func (p *Phone) Type(ctx context.Context, text string) error {
	keys, err := typedKeys(text)
	if err != nil {
		return E.Cause1(ErrInvalid, err)
	}
	if len(keys) == 0 {
		return nil
	}
	return p.act(ctx, action{name: "type " + strconv.Itoa(len(keys)) + " keys", unlocked: true, input: func(ctx context.Context, c *conn, _ phoneGeometry) error {
		return p.gesture(ctx, c, func(input *hid.Client) error {
			for _, usages := range keys {
				if err := pressKeys(ctx, input, usages); err != nil {
					return err
				}
			}
			return nil
		})
	}})
}
