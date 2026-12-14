package protohttp

import (
	"net/http"
	"net/url"
	"strconv"

	api "github.com/AsterLabsHQ/aster-server/api/common/v1"
	"google.golang.org/protobuf/proto"
	pb "google.golang.org/protobuf/reflect/protoreflect"
)

func model(d pb.MessageDescriptor) *api.Model {
	return proto.GetExtension(d.Options(), api.E_Model).(*api.Model)
}
func member(d pb.FieldDescriptor) *api.JsonField {
	return proto.GetExtension(d.Options(), api.E_Member).(*api.JsonField)
}
func spelling(d pb.EnumValueDescriptor) string {
	return proto.GetExtension(d.Options(), api.E_Spelling).(string)
}
func enum(d pb.EnumDescriptor, s string) (pb.Value, bool) {
	values := d.Values()
	for i := 1; i < values.Len(); i++ {
		if v := values.Get(i); spelling(v) == s {
			return pb.ValueOfEnum(v.Number()), true
		}
	}
	return pb.Value{}, false
}

// Conversion has no authority to reject requests. Keep duplicate, malformed
// and noncanonical parameters for the original post-auth validators.
func parameterValue(f pb.FieldDescriptor, s string, newValue func() pb.Value) (pb.Value, bool) {
	switch f.Kind() {
	case pb.MessageKind:
		wrapped := newValue()
		value := f.Message().Fields().ByName("value")
		if value == nil {
			return pb.Value{}, false
		}
		if item, ok := parameterValue(value, s, nil); ok {
			wrapped.Message().Set(value, item)
			return wrapped, true
		}
	case pb.EnumKind:
		return enum(f.Enum(), s)
	case pb.StringKind:
		return pb.ValueOfString(s), true
	case pb.BoolKind:
		if s == "true" || s == "false" {
			return pb.ValueOfBool(s == "true"), true
		}
	case pb.Int64Kind:
		n, err := strconv.ParseInt(s, 10, 64)
		if err == nil && strconv.FormatInt(n, 10) == s {
			return pb.ValueOfInt64(n), true
		}
	}
	return pb.Value{}, false
}

func setParameter(m pb.Message, f pb.FieldDescriptor, values []string) {
	if f.IsList() {
		list := m.Mutable(f).List()
		for _, s := range values {
			v, ok := parameterValue(f, s, list.NewElement)
			if !ok {
				m.Clear(f)
				return
			}
			list.Append(v)
		}
	} else if len(values) == 1 {
		if v, ok := parameterValue(f, values[0], func() pb.Value { return m.NewField(f) }); ok {
			m.Set(f, v)
		}
	}
}

func bindParameters(m pb.Message, query url.Values, headers http.Header) {
	fields := m.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		f := fields.Get(i)
		p := member(f).GetParameter()
		if p == nil {
			continue
		}
		switch p.Location {
		case api.Parameter_QUERY:
			setParameter(m, f, query[f.JSONName()])
		case api.Parameter_HEADER:
			setParameter(m, f, headers.Values(f.JSONName()))
		}
	}
}

func bindPath(m pb.Message, vars url.Values) {
	for key, values := range vars {
		f := m.Descriptor().Fields().ByName(pb.Name(key))
		if f != nil {
			setParameter(m, f, values)
		}
	}
}

func parameterText(f pb.FieldDescriptor, v pb.Value) string {
	switch f.Kind() {
	case pb.EnumKind:
		return spelling(f.Enum().Values().ByNumber(v.Enum()))
	case pb.MessageKind:
		item := f.Message().Fields().ByName("value")
		return parameterText(item, v.Message().Get(item))
	default:
		return v.String()
	}
}

func projectParameters(m pb.Message, vars, query url.Values) {
	m.Range(func(f pb.FieldDescriptor, v pb.Value) bool {
		p := member(f).GetParameter()
		if p == nil || p.Location == api.Parameter_HEADER {
			return true
		}
		target := query
		if p.Location == api.Parameter_PATH {
			target = vars
		}
		if f.IsList() {
			items := v.List()
			target[f.JSONName()] = nil
			for i := 0; i < items.Len(); i++ {
				target.Add(f.JSONName(), parameterText(f, items.Get(i)))
			}
		} else {
			target.Set(f.JSONName(), parameterText(f, v))
		}
		return true
	})
}
