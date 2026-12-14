package protohttp

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	api "github.com/AsterLabsHQ/aster-server/api/common/v1"
	"google.golang.org/protobuf/encoding/protojson"
	pb "google.golang.org/protobuf/reflect/protoreflect"
)

// The shape records presence, JSON names, list order and nulls, which cannot
// all be recovered from a protobuf alone. After binding, typed leaves read
// directly from the message. No encoded HTTP body is retained for replay.
type projection struct {
	root *node
	size int
}

type node struct {
	name     string
	token    json.Token
	children []*node
	read     func() pb.Value
	field    pb.FieldDescriptor
}

func (p *projection) bytes() ([]byte, error) {
	return p.root.appendJSON(make([]byte, 0, p.size))
}

func (n *node) appendJSON(b []byte) ([]byte, error) {
	if n.read != nil {
		value := n.read()
		switch n.field.Kind() {
		case pb.BoolKind:
			return strconv.AppendBool(b, value.Bool()), nil
		case pb.Int64Kind:
			return strconv.AppendInt(b, value.Int(), 10), nil
		case pb.DoubleKind:
			// Retain the decimal spelling when a float64 cannot round-trip it.
			if original, ok := n.token.(json.Number); ok {
				if v, err := original.Float64(); err == nil && v == value.Float() {
					return append(b, original...), nil
				}
			}
			return appendScalar(b, value.Float())
		case pb.EnumKind:
			return appendScalar(b, spelling(n.field.Enum().Values().ByNumber(value.Enum())))
		case pb.StringKind:
			return appendScalar(b, value.String())
		}
	}
	delim, ok := n.token.(json.Delim)
	if !ok {
		// Explicit nulls, open JSON and unknown/ill-typed input must still reach
		// the DTO decoder (including DisallowUnknownFields) without coercion.
		return appendScalar(b, n.token)
	}
	b = append(b, byte(delim))
	for i, child := range n.children {
		if i > 0 {
			b = append(b, ',')
		}
		if delim == '{' {
			key, _ := json.Marshal(child.name)
			b = append(b, key...)
			b = append(b, ':')
		}
		var err error
		b, err = child.appendJSON(b)
		if err != nil {
			return nil, err
		}
	}
	if delim == '{' {
		return append(b, '}'), nil
	}
	return append(b, ']'), nil
}

func appendScalar(b []byte, value any) ([]byte, error) {
	text, err := json.Marshal(value)
	return append(b, text...), err
}

func parse(dec *json.Decoder) (*node, error) {
	token, err := dec.Token()
	if err != nil {
		return nil, err
	}
	n := &node{token: token}
	if token == json.Delim('{') || token == json.Delim('[') {
		for dec.More() {
			var key string
			if token == json.Delim('{') {
				k, err := dec.Token()
				if err != nil {
					return nil, err
				}
				key = k.(string)
			}
			child, err := parse(dec)
			if err != nil {
				return nil, err
			}
			child.name = key
			n.children = append(n.children, child)
		}
		if _, err := dec.Token(); err != nil {
			return nil, err
		}
	}

	return n, nil
}

func bindJSON(m pb.Message, raw []byte) (*projection, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	root, err := parse(dec)
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(raw[dec.InputOffset():])) != 0 {
		return nil, errors.New("extra JSON input")
	}
	p := &projection{root: root, size: len(raw)}
	p.message(m, root)
	return p, nil
}

// Match allOf members without flattening their wire representation. A
// reference and its sibling properties apply to the same JSON object.
func lookup(d pb.MessageDescriptor, key string) []pb.FieldDescriptor {
	fields := d.Fields()
	if f := fields.ByJSONName(key); f != nil && !composed(f) {
		return []pb.FieldDescriptor{f}
	}
	for i := 0; i < fields.Len(); i++ {
		f := fields.Get(i)
		if composed(f) {
			if path := lookup(f.Message(), key); path != nil {
				return append([]pb.FieldDescriptor{f}, path...)
			}
		}
	}
	return nil
}

func composed(f pb.FieldDescriptor) bool {
	x := member(f)
	return x.GetBase() || x.GetAllOf() != 0
}

func scalar(f pb.FieldDescriptor, n *node) (pb.Value, bool) {
	switch k := n.token.(type) {
	case string:
		if f.Kind() == pb.EnumKind {
			return enum(f.Enum(), k)
		}
		if f.Kind() == pb.StringKind {
			return pb.ValueOfString(k), true
		}
	case bool:
		if f.Kind() == pb.BoolKind {
			return pb.ValueOfBool(k), true
		}
	case json.Number:
		if f.Kind() == pb.Int64Kind {
			v, err := k.Int64()
			return pb.ValueOfInt64(v), err == nil
		}
		if f.Kind() == pb.DoubleKind {
			v, err := k.Float64()
			return pb.ValueOfFloat64(v), err == nil
		}
	case nil:
		if member(f).GetNullValue() {
			return pb.ValueOfEnum(0), true
		}
	}
	return pb.Value{}, false
}

// Keep number tokens as json.Number on both sides. Some variants are
// distinguished only by a sentinel such as the empty string or -1.
func constant(f pb.FieldDescriptor) (any, bool) {
	rules := member(f).GetRules()
	if !strings.Contains(rules, `"const"`) {
		return nil, false
	}
	var constraint struct {
		Const any `json:"const"`
	}
	dec := json.NewDecoder(strings.NewReader(rules))
	dec.UseNumber()
	if dec.Decode(&constraint) != nil {
		return nil, false
	}
	return constraint.Const, constraint.Const != nil
}

// Select a oneof using JSON kind, discriminator and property coverage. This
// does not replace validation of business rules or conditional JSON Schema.
func match(f pb.FieldDescriptor, n *node) int {
	if f.IsList() {
		if n.token != json.Delim('[') {
			return 0
		}
		if len(n.children) > 0 && f.Message() != nil {
			return 1 + matchMessage(f.Message(), n.children[0])
		}
		return 1
	}
	if f.IsMap() {
		if n.token == json.Delim('{') {
			return 1
		}
		return 0
	}
	if d := f.Message(); d != nil {
		return matchMessage(d, n)
	}
	if _, ok := scalar(f, n); ok {
		if expected, ok := constant(f); ok {
			if expected == n.token {
				return 100
			}
			return 0
		}
		return 1
	}
	return 0
}

func matchMessage(d pb.MessageDescriptor, n *node) int {
	switch model(d).GetLayout() {
	case api.Layout_VALUE:
		return match(d.Fields().Get(0), n)
	case api.Layout_ONE_OF, api.Layout_ANY_OF, api.Layout_TYPE_SET:
		_, score := variant(d, n)
		return score
	}
	if n.token != json.Delim('{') {
		return 0
	}
	// A shared discriminator (e.g. operator=eq) cannot distinguish a
	// literal comparison from an anchor without the required anchor ID.
	for i := 0; i < d.Fields().Len(); i++ {
		f := d.Fields().Get(i)
		if member(f).GetRequired() == 0 {
			continue
		}
		found := false
		for _, child := range n.children {
			if child.name == f.JSONName() {
				found = true
				break
			}
		}
		if !found {
			return 0
		}
	}
	score := 1
	for _, child := range n.children {
		path := lookup(d, child.name)
		if len(path) == 0 {
			continue
		}
		score++
		f := path[len(path)-1]
		if expected, ok := constant(f); ok {
			if expected != child.token {
				return 0
			}
			score += 100
		} else if f.Kind() == pb.EnumKind && !f.IsList() {
			if _, ok := scalar(f, child); ok {
				score += 10
			}
		}
	}
	return score
}

func variant(d pb.MessageDescriptor, n *node) (pb.FieldDescriptor, int) {
	var best pb.FieldDescriptor
	score := 0
	fields := d.Fields()
	for i := 0; i < fields.Len(); i++ {
		f := fields.Get(i)
		if s := match(f, n); s > score {
			best, score = f, s
		}
	}
	return best, score
}

func (p *projection) message(m pb.Message, n *node) {
	d := m.Descriptor()
	if d.FullName() == "google.protobuf.Value" {
		// Open event data, audit metadata and layouts are opaque. Their original
		// decimal tokens remain authoritative on HTTP.
		if data, err := n.appendJSON(nil); err == nil {
			_ = protojson.Unmarshal(data, m.Interface())
		}
		return
	}
	switch model(d).GetLayout() {
	case api.Layout_VALUE:
		p.field(m, d.Fields().Get(0), n)
	case api.Layout_ONE_OF, api.Layout_ANY_OF, api.Layout_TYPE_SET:
		if f, _ := variant(d, n); f != nil {
			p.field(m, f, n)
		}
	default:
		// A single allOf or reference can wrap a map with arbitrary
		// property names. The whole object belongs to that member.
		if d.Fields().Len() == 1 && composed(d.Fields().Get(0)) {
			p.field(m, d.Fields().Get(0), n)
			return
		}
		if n.token != json.Delim('{') {
			return
		}
		// Resolve a conditional before capturing any scalars. A null
		// previous value alone cannot identify the branch, and the
		// discriminator can occur anywhere in the object.
		condition := model(d).GetCondition()
		branch := 1
		if condition != nil {
			for _, child := range n.children {
				if child.name == condition.Field && child.token == condition.Equals {
					branch = 0
					break
				}
			}
		}
		for _, child := range n.children {
			path := lookup(d, child.name)
			if len(path) == 0 {
				continue
			} // preserve for strict DTO validation
			parent := m
			for _, f := range path[:len(path)-1] {
				parent = parent.Mutable(f).Message()
			}
			field := path[len(path)-1]
			if condition != nil && member(field).GetConditional() {
				parent = parent.Mutable(field).Message()
				field = parent.Descriptor().Fields().Get(branch)
			}
			p.field(parent, field, child)
		}
	}
}

func (p *projection) capture(n *node, f pb.FieldDescriptor, read func() pb.Value) {
	if n.token != nil {
		n.read, n.field = read, f
		if f.Kind() != pb.DoubleKind {
			n.token = nil
		}
	}
}

func (p *projection) field(m pb.Message, f pb.FieldDescriptor, n *node) {
	switch {
	case f.IsList():
		if n.token != json.Delim('[') {
			return
		}
		items := m.Mutable(f).List()
		for _, child := range n.children {
			if f.Message() != nil {
				p.message(items.AppendMutable().Message(), child)
			} else if v, ok := scalar(f, child); ok {
				index := items.Len()
				items.Append(v)
				p.capture(child, f, func() pb.Value { return items.Get(index) })
			}
		}
	case f.IsMap():
		if n.token != json.Delim('{') {
			return
		}
		items := m.Mutable(f).Map()
		for _, child := range n.children {
			key := pb.ValueOfString(child.name).MapKey()
			if f.MapValue().Message() != nil {
				p.message(items.Mutable(key).Message(), child)
			} else if v, ok := scalar(f.MapValue(), child); ok {
				items.Set(key, v)
				p.capture(child, f.MapValue(), func() pb.Value { return items.Get(key) })
			}
		}
	case f.Message() != nil:
		if n.token != nil || model(f.Message()).GetLayout() == api.Layout_ONE_OF {
			p.message(m.Mutable(f).Message(), n)
		}
	default:
		if v, ok := scalar(f, n); ok {
			m.Set(f, v)
			p.capture(n, f, func() pb.Value { return m.Get(f) })
		}
	}
}
