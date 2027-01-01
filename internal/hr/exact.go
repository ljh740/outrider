package hr

import (
	"encoding/json"
	"reflect"
	"strings"
)

// exact 解析 JSON，字段名必须完全一致，重复的字段以最后一个为准。
//
// encoding/json 匹配字段时不分大小写，还会合并重复的字段，注册表中的 Roles 会被当作 roles。
// 用户和其他程序写出的 JSON 都用它读取。
func exact(data []byte, v any) error {
	return json.Unmarshal(prune(data, reflect.TypeOf(v)), v)
}

// prune 删去 t 中没有的字段。类型不符的部分原样保留，由解析时报错。
func prune(data []byte, t reflect.Type) []byte {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if reflect.PointerTo(t).Implements(reflect.TypeFor[json.Unmarshaler]()) {
		return data
	}
	switch t.Kind() {
	case reflect.Struct, reflect.Map:
		var all map[string]json.RawMessage
		if json.Unmarshal(data, &all) != nil || all == nil {
			return data
		}
		if t.Kind() == reflect.Map {
			for name, value := range all {
				all[name] = prune(value, t.Elem())
			}
			return encoded(all)
		}
		kept := map[string]json.RawMessage{}
		for f := range t.Fields() {
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if value, ok := all[name]; ok && name != "" {
				kept[name] = prune(value, f.Type)
			}
		}
		return encoded(kept)
	case reflect.Slice:
		var all []json.RawMessage
		if json.Unmarshal(data, &all) != nil || all == nil {
			return data
		}
		for i, value := range all {
			all[i] = prune(value, t.Elem())
		}
		return encoded(all)
	}
	return data
}

func encoded(v any) []byte {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err) // 各部分都来自已经解析过的 JSON
	}
	return data
}
