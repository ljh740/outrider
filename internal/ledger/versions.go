package ledger

// Versions 是读写同一份台账的程序共同报告的数据版本，供两个独立组件直接比较。
type Versions struct {
	Schema int `json:"schema_version"`
	Input  int `json:"input_schema"`
}

// CompiledVersions 返回编译进本程序的台账代码版本，不打开任何数据库。
func CompiledVersions() Versions { return Versions{Schema: SchemaVersion, Input: InputSchema} }
