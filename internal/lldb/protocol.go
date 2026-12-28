// Package lldb drives the LLDB of a Swift or LLVM toolchain on this computer through its
// debug adapter, lldb-dap: it finds the toolchain, runs an adapter, lets several clients
// share its one session, an editor and an agent say, and finds the sources of a build made
// on another computer.
package lldb

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
)

// Message is a message of the Debug Adapter Protocol: a request, a response or an event
// (https://microsoft.github.io/debug-adapter-protocol/specification).
type Message struct {
	Seq  int    `json:"seq"`
	Type string `json:"type"`
	// Command and Arguments are a request's; a response repeats the command.
	Command   string          `json:"command,omitempty"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	// RequestSeq, Success, Message and Body are a response's, and Event and Body an event's.
	RequestSeq int             `json:"request_seq,omitempty"`
	Success    *bool           `json:"success,omitempty"`
	Message    string          `json:"message,omitempty"`
	Event      string          `json:"event,omitempty"`
	Body       json.RawMessage `json:"body,omitempty"`
}

const (
	typeRequest  = "request"
	typeResponse = "response"
	typeEvent    = "event"

	contentLength = "Content-Length:"
	// messageLimit bounds one message, headerLimit one line of its header.
	messageLimit = 64 << 20
	headerLimit  = 256
)

// Preamble is how every message starts, which tells the protocol from HTTP on one port.
const Preamble = "Content-Length"

// ReadMessage reads the next message. Anything but the protocol's own header ends the
// reading: a page of a browser can make it send text of its choice to a local port, but not
// without a request line before it.
func ReadMessage(reader *bufio.Reader) (*Message, error) {
	length := -1
	for {
		line, err := reader.ReadSlice('\n')
		if err != nil {
			if errors.Is(err, bufio.ErrBufferFull) || len(line) > headerLimit {
				err = E.New("a header line is too long for the debug adapter protocol")
			}
			return nil, err
		}
		text := strings.TrimRight(string(line), "\r\n")
		if text == "" {
			if length < 0 {
				return nil, E.New("a message of the debug adapter protocol without its length")
			}
			break
		}
		name, value, found := strings.Cut(text, ":")
		if !found || len(text) > headerLimit || strings.ContainsAny(name, " /") {
			return nil, E.New("not a header of the debug adapter protocol: ", strconv.Quote(text[:min(len(text), 40)]))
		}
		if strings.EqualFold(name, Preamble) {
			if length, err = strconv.Atoi(strings.TrimSpace(value)); err != nil || length < 0 || length > messageLimit {
				return nil, E.New("a message of the debug adapter protocol of ", strings.TrimSpace(value), " bytes")
			}
		}
	}
	data := make([]byte, length)
	if _, err := io.ReadFull(reader, data); err != nil {
		return nil, err
	}
	message := new(Message)
	if err := json.Unmarshal(data, message); err != nil {
		return nil, E.Cause(err, "read a message of the debug adapter protocol")
	}
	return message, nil
}

// WriteMessage writes a message.
func WriteMessage(writer io.Writer, message *Message) error {
	data, err := json.Marshal(message)
	if err != nil {
		return err
	}
	_, err = writer.Write(append(fmt.Appendf(nil, contentLength+" %d\r\n\r\n", len(data)), data...))
	return err
}

// Failure is the error a response reports, or nil.
func (m *Message) Failure() error {
	if m.Success == nil || *m.Success {
		return nil
	}
	var body struct {
		Error struct {
			Format string `json:"format"`
		} `json:"error"`
	}
	_ = json.Unmarshal(m.Body, &body)
	text := body.Error.Format
	if text == "" {
		text = m.Message
	}
	if text == "" {
		text = "the request failed"
	}
	return E.New("lldb: ", strings.TrimSpace(text))
}

// Event makes an event.
func Event(name string, body any) *Message {
	return &Message{Type: typeEvent, Event: name, Body: encode(body)}
}

// Respond makes the response to a request: a failure when err is set.
func Respond(request *Message, body any, err error) *Message {
	success := err == nil
	out := &Message{Type: typeResponse, Command: request.Command, RequestSeq: request.Seq, Success: &success}
	if err != nil {
		out.Message = err.Error()
		body = map[string]any{"error": map[string]any{"id": 1, "format": strings.NewReplacer("{", "(", "}", ")").Replace(err.Error()), "showUser": true}}
	}
	if body != nil {
		out.Body = encode(body)
	}
	return out
}

func encode(value any) json.RawMessage {
	if value == nil {
		return nil
	}
	if raw, isRaw := value.(json.RawMessage); isRaw {
		return raw
	}
	data, _ := json.Marshal(value)
	return data
}
