// Package views reads what an app tells Xcode's view debugger of its interface: its windows,
// views, layers, view controllers and constraints, with their properties and pictures.
package views

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/png"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
)

// Rect is a rectangle in points.
type Rect struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

// Kind tells what an object of the interface is.
type Kind string

const (
	KindWindow Kind = "window"
	KindView   Kind = "view"
	// KindLayer is a layer that is no view's own, as the ones SwiftUI draws its content in.
	KindLayer Kind = "layer"
)

// Object is a window, a view or a layer.
type Object struct {
	// Address is the object's address in the app, as 0x….
	Address string `json:"address"`
	// Class is its class, written as in Swift for a class of Swift's.
	Class string `json:"class"`
	Kind  Kind   `json:"kind"`
	// Text is what it shows or is called, for a label, a button or an accessible view.
	Text string `json:"text,omitempty"`
	// Frame is where it is within its parent, and Absolute within its window.
	Frame    Rect `json:"frame"`
	Absolute Rect `json:"absolute"`
	// Controller is the class of the view controller whose view it is.
	Controller string  `json:"controller,omitempty"`
	Hidden     bool    `json:"hidden,omitempty"`
	Alpha      float64 `json:"alpha"`
	// Ambiguous tells that the constraints do not settle where it is.
	Ambiguous bool      `json:"ambiguous,omitempty"`
	Children  []*Object `json:"children,omitempty"`
	// HasPicture tells that the object draws something itself, of which there is a picture:
	// most containers draw nothing.
	HasPicture bool `json:"picture,omitempty"`

	own         *rawObject
	constraints []string
}

// Property is one property of an object, with its value written out.
type Property struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Hierarchy is an app's interface at one moment.
type Hierarchy struct {
	Windows []*Object `json:"windows"`
	// Taken is when the app was asked.
	Taken time.Time `json:"taken"`

	objects map[string]*Object
	raw     map[string]*rawObject
	// blank tells of the pictures seen whether nothing is in them: those of the containers
	// that fill the screen are the same.
	blank map[string]bool
}

type rawGroup struct {
	ID      string       `json:"groupingID"`
	Objects []*rawObject `json:"debugHierarchyObjects"`
}

type rawObject struct {
	ID         string        `json:"objectID"`
	Class      string        `json:"className"`
	Properties []rawProperty `json:"properties"`
	Children   *rawGroup     `json:"childGroup"`
	Groups     []rawGroup    `json:"additionalGroups"`

	byName map[string]*rawProperty
}

type rawProperty struct {
	Name   string          `json:"propertyName"`
	Format string          `json:"propertyFormat"`
	Value  json.RawMessage `json:"propertyValue"`
}

const (
	groupWindows     = "com.apple.UIKit.UIWindow"
	groupViews       = "com.apple.UIKit.UIView"
	groupLayers      = "com.apple.QuartzCore.CALayer"
	groupControllers = "com.apple.UIKit.UIViewController"
	groupConstraints = "com.apple.UIKit.NSLayoutConstraint"

	pictureProperty = "snapshotImage"
)

// Left out of what an app is asked for: each is some megabytes and shows nothing the other
// properties do not.
var CostlyProperties = []string{"encodedPresentationLayer", "snapshotImageRenderedUsingDrawHierarchyInRect", "dbgSubviewHierarchy"}

// Parse reads the answer of an app.
func Parse(data []byte) (*Hierarchy, error) {
	var answer struct {
		Groups map[string]rawGroup `json:"topLevelGroups"`
	}
	if err := json.Unmarshal(data, &answer); err != nil {
		return nil, E.Cause(err, "read what the app says of its views")
	}
	h := &Hierarchy{Taken: time.Now(), objects: make(map[string]*Object), raw: make(map[string]*rawObject), blank: make(map[string]bool)}
	for _, group := range answer.Groups {
		h.index(&group)
	}
	windows, found := answer.Groups[groupWindows]
	if !found {
		return nil, E.New("the app has no windows")
	}
	controllers := make(map[string]string)
	h.eachController(answer.Groups[groupControllers], func(controller *rawObject) {
		for _, view := range controller.references(groupViews) {
			controllers[view] = ClassName(controller.Class)
		}
	})
	views := make(map[string]bool)
	for _, it := range h.raw {
		if it.isView() {
			for _, layer := range it.references(groupLayers) {
				views[layer] = true
			}
		}
	}
	for _, window := range windows.Objects {
		object := h.build(window, KindWindow, Rect{}, controllers, views)
		h.Windows = append(h.Windows, object)
	}
	// The window in front of the others comes first.
	slices.SortStableFunc(h.Windows, func(a, b *Object) int { return boolean(b.isKey()) - boolean(a.isKey()) })
	return h, nil
}

func boolean(value bool) int {
	if value {
		return 1
	}
	return 0
}

func (o *Object) isKey() bool {
	return o.own.flag("keyWindow")
}

// index notes every object of a group and within it by its address.
func (h *Hierarchy) index(group *rawGroup) {
	for _, it := range group.Objects {
		if it.Class != "" {
			it.byName = make(map[string]*rawProperty, len(it.Properties))
			for index := range it.Properties {
				it.byName[it.Properties[index].Name] = &it.Properties[index]
			}
			h.raw[it.ID] = it
		}
		if it.Children != nil {
			h.index(it.Children)
		}
		for index := range it.Groups {
			h.index(&it.Groups[index])
		}
	}
}

func (h *Hierarchy) eachController(group rawGroup, visit func(*rawObject)) {
	for _, it := range group.Objects {
		visit(it)
		if it.Children != nil {
			h.eachController(*it.Children, visit)
		}
	}
}

// references are the addresses of the objects of a group an object refers to.
func (o *rawObject) references(group string) []string {
	var out []string
	for _, it := range o.Groups {
		if it.ID == group {
			for _, object := range it.Objects {
				out = append(out, object.ID)
			}
		}
	}
	return out
}

func (o *rawObject) isView() bool {
	return o.byName["layerClass"] != nil || o.byName["userInteractionEnabled"] != nil
}

func (h *Hierarchy) build(raw *rawObject, kind Kind, parent Rect, controllers map[string]string, viewLayers map[string]bool) *Object {
	object := &Object{
		Address: raw.ID, Class: ClassName(raw.Class), Kind: kind, Frame: raw.rect("frame"), Controller: controllers[raw.ID], Hidden: raw.flag("hidden"),
		Alpha: 1, Ambiguous: raw.flag("hasAmbiguousLayout"), Text: raw.title(), own: raw, constraints: raw.references(groupConstraints),
	}
	if raw.has("alpha") {
		object.Alpha = raw.number("alpha")
	} else if raw.has("opacity") {
		object.Alpha = raw.number("opacity")
	}
	object.HasPicture = h.draws(raw)
	object.Absolute = Rect{parent.X + object.Frame.X, parent.Y + object.Frame.Y, object.Frame.Width, object.Frame.Height}
	h.objects[raw.ID] = object
	// What is within is placed by the bounds, which a scroll view moves.
	bounds := raw.rect("bounds")
	origin := Rect{X: object.Absolute.X - bounds.X, Y: object.Absolute.Y - bounds.Y}
	layers := []*rawObject{raw}
	if kind != KindLayer {
		layers = layers[:0]
		for _, id := range raw.references(groupLayers) {
			if layer := h.raw[id]; layer != nil {
				layers = append(layers, layer)
			}
		}
	}
	for _, layer := range layers {
		if layer.Children == nil {
			continue
		}
		for _, child := range layer.Children.Objects {
			// The layer of a view within is that view's.
			if child.Class != "" && !viewLayers[child.ID] {
				object.Children = append(object.Children, h.build(child, KindLayer, origin, controllers, viewLayers))
			}
		}
	}
	if kind != KindLayer && raw.Children != nil {
		for _, child := range raw.Children.Objects {
			if child.Class != "" {
				object.Children = append(object.Children, h.build(child, KindView, origin, controllers, viewLayers))
			}
		}
	}
	return object
}

// draws tells whether an object's picture shows anything.
func (h *Hierarchy) draws(raw *rawObject) bool {
	if !raw.has(pictureProperty) {
		return false
	}
	value := string(raw.byName[pictureProperty].Value)
	blank, known := h.blank[value]
	if !known {
		blank = isBlank(raw.picture())
		h.blank[value] = blank
	}
	return !blank
}

// isBlank tells whether a PNG is transparent all over.
func isBlank(data []byte) bool {
	picture, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return false
	}
	var pixels []byte
	depth := 4
	switch picture := picture.(type) {
	case *image.NRGBA:
		pixels = picture.Pix
	case *image.RGBA:
		pixels = picture.Pix
	case *image.NRGBA64:
		pixels, depth = picture.Pix, 8
	case *image.RGBA64:
		pixels, depth = picture.Pix, 8
	default:
		return false
	}
	for at := depth - depth/4; at < len(pixels); at += depth {
		if pixels[at] != 0 {
			return false
		}
	}
	return true
}

// Find answers an object by its address.
func (h *Hierarchy) Find(address string) (*Object, bool) {
	object, found := h.objects[strings.ToLower(address)]
	return object, found
}

// Picture is a PNG of what an object itself draws, without what is within it.
func (o *Object) Picture() []byte {
	if !o.HasPicture {
		return nil
	}
	return o.own.picture()
}

func (o *rawObject) picture() []byte {
	property := o.byName[pictureProperty]
	if property == nil {
		return nil
	}
	var value struct {
		Data string `json:"imageData"`
	}
	if json.Unmarshal(property.Value, &value) != nil {
		return nil
	}
	data, err := base64.StdEncoding.DecodeString(value.Data)
	if err != nil {
		return nil
	}
	return data
}

// Properties are an object's properties that have a value, by name.
func (o *Object) Properties() []Property {
	var out []Property
	for _, property := range o.own.Properties {
		if strings.HasPrefix(property.Name, "dbgInspected") {
			// Told again under another name.
			continue
		}
		if value := property.text(); value != "" {
			out = append(out, Property{property.Name, value})
		}
	}
	slices.SortFunc(out, func(a, b Property) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// Constraints describes the constraints that belong to an object.
func (h *Hierarchy) Constraints(o *Object) []string {
	var out []string
	for _, id := range o.constraints {
		constraint := h.raw[id]
		if constraint == nil {
			continue
		}
		text := constraint.string("inspectedDebugDescription")
		if text == "" {
			text = constraint.Class + " " + id
		}
		if priority := constraint.number("priority"); priority != 0 && priority != requiredPriority && !strings.Contains(text, "priority:") {
			text += " priority " + number(priority)
		}
		out = append(out, text)
	}
	return out
}

const requiredPriority = 1000

func (o *rawObject) has(name string) bool {
	property := o.byName[name]
	return property != nil && len(property.Value) > 0 && string(property.Value) != "null"
}

func (o *rawObject) string(name string) string {
	property := o.byName[name]
	if property == nil {
		return ""
	}
	var text string
	_ = json.Unmarshal(property.Value, &text)
	return text
}

func (o *rawObject) flag(name string) bool {
	return o.string(name) == "1"
}

func (o *rawObject) number(name string) float64 {
	value, _ := strconv.ParseFloat(o.string(name), 64)
	return value
}

func (o *rawObject) rect(name string) Rect {
	property := o.byName[name]
	if property == nil {
		return Rect{}
	}
	numbers := property.numbers()
	if len(numbers) != 4 {
		return Rect{}
	}
	return Rect{numbers[0], numbers[1], numbers[2], numbers[3]}
}

// title is what an object shows, or else what it is called for those who do not see it.
func (o *rawObject) title() string {
	for _, name := range []string{"text", "dbgFormattedDisplayName", "currentTitle", "title", "accessibilityLabel", "accessibilityIdentifier"} {
		if text := strings.TrimSpace(o.string(name)); text != "" {
			return text
		}
	}
	return ""
}

func (p *rawProperty) numbers() []float64 {
	var texts []string
	if json.Unmarshal(p.Value, &texts) != nil {
		return nil
	}
	out := make([]float64, len(texts))
	for index, text := range texts {
		value, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return nil
		}
		out[index] = value
	}
	return out
}

// text writes a property's value: numbers come as hexadecimal floats, and what is no number
// as an object of its own shape.
func (p *rawProperty) text() string {
	if len(p.Value) == 0 || string(p.Value) == "null" {
		return ""
	}
	switch p.Format {
	case "b":
		if strings.Contains(string(p.Value), "1") {
			return "true"
		}
		return "false"
	case "image":
		return pictureText(p.Value)
	case "color":
		return colorText(p.Value)
	case "font":
		return fontText(p.Value)
	case "objectInfo":
		var object struct {
			Class   string `json:"className"`
			Address string `json:"memoryAddress"`
		}
		if json.Unmarshal(p.Value, &object) != nil || object.Address == "" {
			return ""
		}
		return ClassName(object.Class) + " " + object.Address
	case "public.data":
		return ""
	}
	if numbers := p.numbers(); numbers != nil {
		texts := make([]string, len(numbers))
		for index, value := range numbers {
			texts[index] = number(value)
		}
		return strings.Join(texts, ", ")
	}
	var text string
	if json.Unmarshal(p.Value, &text) != nil {
		return string(p.Value)
	}
	if strings.Contains(p.Format, "f") && !strings.Contains(p.Format, ".") {
		if value, err := strconv.ParseFloat(text, 64); err == nil {
			return number(value)
		}
	}
	return text
}

// number writes a number of points without more digits than are seen.
func number(value float64) string {
	return strconv.FormatFloat(math.Round(value*1000)/1000, 'f', -1, 64)
}

func pictureText(value json.RawMessage) string {
	var picture struct {
		Data string `json:"imageData"`
	}
	if json.Unmarshal(value, &picture) != nil || picture.Data == "" {
		return ""
	}
	// A PNG's size stands in its first 24 bytes.
	head, err := base64.StdEncoding.DecodeString(picture.Data[:min(len(picture.Data), 32)])
	if err != nil || len(head) < 24 {
		return "a picture"
	}
	return "a picture of " + strconv.Itoa(int(binary.BigEndian.Uint32(head[16:]))) + "x" + strconv.Itoa(int(binary.BigEndian.Uint32(head[20:]))) + " pixels"
}

func colorText(value json.RawMessage) string {
	var color struct {
		Name       string   `json:"colorName"`
		Space      string   `json:"colorSpaceName"`
		Components []string `json:"componentValues"`
	}
	if json.Unmarshal(value, &color) != nil {
		return ""
	}
	components := make([]string, 0, len(color.Components))
	for _, text := range color.Components {
		if component, err := strconv.ParseFloat(text, 64); err == nil {
			components = append(components, number(component))
		}
	}
	space := strings.TrimPrefix(color.Space, "kCGColorSpace")
	return strings.TrimSpace(strings.TrimSpace(color.Name+" "+space) + " (" + strings.Join(components, ", ") + ")")
}

func fontText(value json.RawMessage) string {
	var font struct {
		Name string `json:"fontName"`
		Size string `json:"pointSize"`
	}
	if json.Unmarshal(value, &font) != nil {
		return ""
	}
	size, _ := strconv.ParseFloat(font.Size, 64)
	return font.Name + " " + number(size)
}

// Text writes the tree, a line for each object: its class and address, where it is in its
// window, and what it shows. Layers are left out unless asked for, but for those in SwiftUI's
// place of views that show something. At most limit lines are written; 0 writes all.
func (h *Hierarchy) Text(root *Object, layers bool, limit int) string {
	var out strings.Builder
	lines, left := 0, 0
	var write func(object *Object, depth int)
	write = func(object *Object, depth int) {
		if object.Kind == KindLayer && !layers {
			return
		}
		if limit > 0 && lines >= limit {
			left++
		} else {
			lines++
			out.WriteString(strings.Repeat("  ", depth) + object.line() + "\n")
		}
		for _, child := range object.Children {
			write(child, depth+1)
		}
	}
	if root != nil {
		write(root, 0)
	} else {
		for _, window := range h.Windows {
			write(window, 0)
		}
	}
	if left > 0 {
		out.WriteString("… and " + strconv.Itoa(left) + " more; name an object to see what is within it\n")
	}
	return out.String()
}

// Describe writes everything about an object: its place in the tree, its properties, its
// constraints, and what is within it.
func (h *Hierarchy) Describe(o *Object, layers bool, limit int) string {
	var out strings.Builder
	out.WriteString(o.line() + "\n\nProperties:\n")
	for _, property := range o.Properties() {
		out.WriteString("  " + property.Name + ": " + shorten(strings.ReplaceAll(property.Value, "\n", " "), 300) + "\n")
	}
	if constraints := h.Constraints(o); len(constraints) > 0 {
		out.WriteString("\nConstraints:\n")
		for _, constraint := range constraints {
			out.WriteString("  " + constraint + "\n")
		}
	}
	if len(o.Children) > 0 {
		out.WriteString("\nWithin it:\n")
		for _, child := range o.Children {
			out.WriteString(h.Text(child, layers, limit))
		}
	}
	return out.String()
}

func (o *Object) line() string {
	text := o.Class + " " + o.Address + " (" + number(o.Absolute.X) + ", " + number(o.Absolute.Y) + " " + number(o.Frame.Width) + "x" + number(o.Frame.Height) + ")"
	if o.Text != "" {
		text += " " + strconv.Quote(shorten(o.Text, 80))
	}
	if o.Controller != "" {
		text += " [" + o.Controller + "]"
	}
	if o.Hidden {
		text += " hidden"
	}
	if o.Alpha != 1 {
		text += " alpha " + number(o.Alpha)
	}
	if o.Ambiguous {
		text += " ambiguous layout"
	}
	return text
}

func shorten(text string, most int) string {
	runes := []rune(text)
	if len(runes) <= most {
		return text
	}
	return string(runes[:most]) + "…"
}
