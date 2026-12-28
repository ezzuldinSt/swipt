package debugger

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/coredevice/debugserver"
)

// What Xcode's view debugger shows is told by the app itself: iOS comes with the library
// Xcode has an app load for it, which walks the app's windows, views, layers, view
// controllers and constraints and answers their properties, and their pictures, as JSON. The
// request is JSON too, passed as base64.

const (
	// loadNow is dlopen's RTLD_NOW.
	loadNow = 2
)

// HierarchyAction is one thing a view hierarchy request asks of the objects found.
type HierarchyAction struct {
	Class string `json:"actionClass"`
	// Visibility chooses the properties by how costly they are.
	Visibility int `json:"visibility,omitempty"`
	// PropertyNames are the only properties to answer, or the ones to leave out.
	PropertyNames          []string `json:"propertyNames,omitempty"`
	PropertyNamesExclusive bool     `json:"propertyNamesAreExclusive,omitempty"`
	Options                int      `json:"options,omitempty"`
	OptionsComparison      int      `json:"optionsComparisonStyle,omitempty"`
}

// Base64 is the request as it is passed.
func (r HierarchyRequest) Base64() (string, error) {
	data, err := json.Marshal(r)
	return base64.StdEncoding.EncodeToString(data), err
}

const (
	// ViewDebuggerLibrary is iOS's library that answers the requests, as the class ViewDebuggerHub.
	ViewDebuggerLibrary = "/usr/lib/libViewDebuggerSupport.dylib"
	ViewDebuggerHub     = "DebugHierarchyTargetHub"
	// HierarchyWait is how long an app may take to answer with its views' pictures.
	HierarchyWait = 60 * time.Second
	// HierarchyMost bounds the answer that is taken.
	HierarchyMost = 256 << 20

	discoverAll         = 1
	propertyActionClass = "DebugHierarchyPropertyAction"
	everyVisibility     = 15
)

// NewHierarchyRequest asks for the whole interface with every property but some.
func NewHierarchyRequest(without []string) HierarchyRequest {
	return HierarchyRequest{Version: 3, Discovery: discoverAll, Actions: []HierarchyAction{{
		Class: propertyActionClass, Visibility: everyVisibility, PropertyNames: without, PropertyNamesExclusive: true,
	}}}
}

// HierarchyRequest asks an app for its view hierarchy.
type HierarchyRequest struct {
	Name        string            `json:"DBGHierarchyRequestName,omitempty"`
	Identifier  string            `json:"DBGHierarchyRequestIdentifier,omitempty"`
	Version     float64           `json:"DBGHierarchyRequestInitiatorVersionKey"`
	Priority    int               `json:"DBGHierarchyRequestPriority"`
	Compression bool              `json:"DBGHierarchyRequestTransportCompression"`
	Discovery   int               `json:"DBGHierarchyObjectDiscovery"`
	Actions     []HierarchyAction `json:"DBGHierarchyRequestActions,omitempty"`
}

// ViewHierarchy has the stopped app describe its interface, and answers its JSON. thread is
// the main thread, which an interface belongs to.
func (s *Session) ViewHierarchy(ctx context.Context, thread uint64, request HierarchyRequest) ([]byte, error) {
	hub, err := s.class(ctx, thread, ViewDebuggerHub)
	if err != nil {
		return nil, err
	}
	if hub == 0 {
		if _, err = s.CallNamed(ctx, thread, "dlopen", Text(ViewDebuggerLibrary), Value(loadNow)); err != nil {
			return nil, E.Cause(err, "load the view debugger's library")
		}
		if hub, err = s.class(ctx, thread, ViewDebuggerHub); err != nil {
			return nil, err
		}
		if hub == 0 {
			return nil, E.New("the app could not load ", ViewDebuggerLibrary)
		}
	}
	encoded, err := request.Base64()
	if err != nil {
		return nil, err
	}
	message := func(receiver uint64, name string, arguments ...uint64) (uint64, error) {
		send, err := s.FunctionAddress(ctx, thread, "objc_msgSend")
		if err != nil {
			return 0, err
		}
		selector, err := s.selector(ctx, thread, name)
		if err != nil {
			return 0, err
		}
		return s.Call(ctx, thread, send, append([]uint64{receiver, selector}, arguments...)...)
	}
	shared, err := message(hub, "sharedHub")
	if err != nil {
		return nil, err
	}
	text, err := s.operand(ctx, thread, `@"`+encoded+`"`, false)
	if err != nil {
		return nil, err
	}
	s.calls.patience = HierarchyWait
	_, err = message(shared, "performRequestInPlaceWithRequestInBase64:", text)
	s.calls.patience = 0
	if err != nil {
		return nil, E.Cause(err, "ask the app for its views")
	}
	length, err := message(shared, "currentResponseLength")
	if err != nil {
		return nil, err
	}
	address, err := message(shared, "currentResponseBytes")
	if err != nil {
		return nil, err
	}
	if length == 0 || length > HierarchyMost || address == 0 {
		return nil, E.New("the app answered ", length, " bytes about its views")
	}
	parts, err := s.client.ReadMany(ctx, []debugserver.MemoryRange{{Address: s.client.StripPointer(address), Length: int(length)}})
	if err != nil {
		return nil, err
	}
	if uint64(len(parts[0])) < length {
		return nil, E.New("only ", len(parts[0]), " of the ", length, " bytes about the app's views could be read")
	}
	// The app keeps the pictures until it is told otherwise.
	_, _ = message(shared, "clearAllRequestsAndData")
	return parts[0], nil
}
