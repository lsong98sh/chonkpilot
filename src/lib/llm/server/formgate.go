// 表单填写结构门禁（AIFORM-1，2026-11-21）。
//
// 输入是前端提交的**生效字段清单**（已经按条件规则过滤）+ 模型提议的 patch。
// 本文件只做**结构校验**：未知 key、不可填/敏感/编辑态不可改、类型、枚举、数组行、
// 字符串长度/格式、数值范围。条件必填（requiredIf）不在这里硬校验——它由前端解析并
// 体现在字段的 required 上，最终保存仍由既有表单校验兜底。
package server

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strings"
)

// formGateValidate 校验 patch，返回可安全回填的子集与错误列表。
//
// 语义对齐 AOP JsonSchemaGate.validatePatch：
//   - 只接受 fields 中出现的 key；
//   - 出现任何错误 → 整个 patch 清空（模型下一轮按错误修正）；
//   - required 不硬校验，只用于 missing 计算。
func formGateValidate(fields []formFillField, patch map[string]any, mode string) (map[string]any, []string) {
	valid := map[string]any{}
	if len(patch) == 0 {
		return valid, nil
	}
	byKey := make(map[string]formFillField, len(fields))
	for _, field := range fields {
		if strings.TrimSpace(field.Key) == "" {
			continue
		}
		byKey[field.Key] = field
	}

	var errs []string
	for key, value := range patch {
		field, ok := byKey[key]
		if !ok {
			errs = append(errs, "/"+key+": 不是表单允许的字段")
			continue
		}
		if field.Sensitive {
			errs = append(errs, "/"+key+": 敏感字段不允许 AI 填写")
			continue
		}
		if field.Fillable != nil && !*field.Fillable {
			errs = append(errs, "/"+key+": 该字段不允许 AI 填写")
			continue
		}
		if field.Immutable && mode == "edit" {
			errs = append(errs, "/"+key+": 编辑态不可修改")
			continue
		}
		if err := validateFormFieldValue(field, value); err != nil {
			errs = append(errs, "/"+key+": "+err.Error())
			continue
		}
		valid[key] = value
	}
	if len(errs) > 0 {
		return map[string]any{}, errs
	}
	return valid, nil
}

// validateFormFieldValue 校验单个字段值：优先用字段自带的 schema，否则按 type/options。
func validateFormFieldValue(field formFillField, value any) error {
	if value == nil {
		return nil
	}
	if len(field.Options) > 0 {
		text := fmt.Sprint(value)
		matched := false
		for _, option := range field.Options {
			if option == text {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("取值必须是 %s 之一", strings.Join(field.Options, "/"))
		}
	}
	if len(field.Schema) > 0 {
		var schema map[string]any
		if err := json.Unmarshal(field.Schema, &schema); err != nil {
			return fmt.Errorf("字段 schema 不合法")
		}
		return validateJSONSchema(schema, value, false, "")
	}
	switch strings.ToLower(strings.TrimSpace(field.Type)) {
	case "", "any":
		return nil
	case "string":
		if _, ok := value.(string); !ok {
			return fmt.Errorf("需要是 string")
		}
	case "number":
		if _, ok := asFloat(value); !ok {
			return fmt.Errorf("需要是 number")
		}
	case "integer":
		f, ok := asFloat(value)
		if !ok || math.Trunc(f) != f {
			return fmt.Errorf("需要是 integer")
		}
	case "boolean":
		if _, ok := value.(bool); !ok {
			return fmt.Errorf("需要是 boolean")
		}
	case "enum":
		// options 已在上方校验；无 options 时退化为 string。
		if _, ok := value.(string); !ok {
			return fmt.Errorf("需要是 string")
		}
	case "array":
		if _, ok := value.([]any); !ok {
			return fmt.Errorf("需要是 array")
		}
	case "object":
		if _, ok := value.(map[string]any); !ok {
			return fmt.Errorf("需要是 object")
		}
	}
	return nil
}

// validateJSONSchema 是 JSON Schema 子集校验（结构门禁用）。
// 支持: type / enum / properties / required / additionalProperties / items /
// minItems / maxItems / minLength / maxLength / pattern / format=date|uri /
// minimum / maximum。
func validateJSONSchema(schema map[string]any, value any, partial bool, path string) error {
	if schema == nil || value == nil {
		return nil
	}
	typeName := asString(schema["type"])
	if typeName != "" && !jsonTypeMatches(typeName, value) {
		return fmt.Errorf("%s: 需要是 %s", pointer(path), typeName)
	}
	if enumValues, ok := schema["enum"].([]any); ok && len(enumValues) > 0 {
		matched := false
		for _, item := range enumValues {
			if sameJSONValue(item, value) {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("%s: 取值不在枚举内", pointer(path))
		}
	}
	switch {
	case typeName == "object" || isMap(value):
		return validateJSONObject(schema, value, partial, path)
	case typeName == "array" || isSlice(value):
		return validateJSONArray(schema, value, path)
	case typeName == "string" || isString(value):
		return validateJSONString(schema, value, path)
	case typeName == "number" || typeName == "integer" || isNumber(value):
		return validateJSONNumber(schema, value, path)
	}
	return nil
}

func validateJSONObject(schema map[string]any, value any, partial bool, path string) error {
	object, ok := value.(map[string]any)
	if !ok {
		return fmt.Errorf("%s: 需要是 object", pointer(path))
	}
	properties, _ := schema["properties"].(map[string]any)
	if !partial {
		if required, ok := schema["required"].([]any); ok {
			for _, item := range required {
				key := asString(item)
				if key == "" {
					continue
				}
				if _, exists := object[key]; !exists {
					return fmt.Errorf("%s: 缺少必填字段 %s", pointer(path), key)
				}
			}
		}
	}
	for key, child := range object {
		propertySchema, ok := properties[key].(map[string]any)
		if !ok {
			if additional, ok := schema["additionalProperties"].(bool); ok && !additional {
				return fmt.Errorf("%s: 不允许的字段 %s", pointer(path), key)
			}
			continue
		}
		if err := validateJSONSchema(propertySchema, child, partial, path+"/"+key); err != nil {
			return err
		}
	}
	return nil
}

func validateJSONArray(schema map[string]any, value any, path string) error {
	items, ok := value.([]any)
	if !ok {
		return fmt.Errorf("%s: 需要是 array", pointer(path))
	}
	if min, ok := asFloat(schema["minItems"]); ok && float64(len(items)) < min {
		return fmt.Errorf("%s: 至少需要 %d 项", pointer(path), int(min))
	}
	if max, ok := asFloat(schema["maxItems"]); ok && float64(len(items)) > max {
		return fmt.Errorf("%s: 最多允许 %d 项", pointer(path), int(max))
	}
	itemSchema, _ := schema["items"].(map[string]any)
	if itemSchema != nil {
		for index, item := range items {
			// 数组行始终按完整对象校验（行内 required 必须满足）。
			if err := validateJSONSchema(itemSchema, item, false, fmt.Sprintf("%s/%d", path, index)); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateJSONString(schema map[string]any, value any, path string) error {
	text, ok := value.(string)
	if !ok {
		return fmt.Errorf("%s: 需要是 string", pointer(path))
	}
	if min, ok := asFloat(schema["minLength"]); ok && float64(len(text)) < min {
		return fmt.Errorf("%s: 长度不能少于 %d", pointer(path), int(min))
	}
	if max, ok := asFloat(schema["maxLength"]); ok && float64(len(text)) > max {
		return fmt.Errorf("%s: 长度不能超过 %d", pointer(path), int(max))
	}
	if pattern := asString(schema["pattern"]); pattern != "" {
		re, err := regexp.Compile(pattern)
		if err == nil && !re.MatchString(text) {
			return fmt.Errorf("%s: 格式不匹配 %s", pointer(path), pattern)
		}
	}
	if format := asString(schema["format"]); format == "date" {
		if !regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`).MatchString(text) {
			return fmt.Errorf("%s: 需要是 YYYY-MM-DD", pointer(path))
		}
	}
	return nil
}

func validateJSONNumber(schema map[string]any, value any, path string) error {
	number, ok := asFloat(value)
	if !ok {
		return fmt.Errorf("%s: 需要是 number", pointer(path))
	}
	if min, ok := asFloat(schema["minimum"]); ok && number < min {
		return fmt.Errorf("%s: 不能小于 %v", pointer(path), min)
	}
	if max, ok := asFloat(schema["maximum"]); ok && number > max {
		return fmt.Errorf("%s: 不能大于 %v", pointer(path), max)
	}
	return nil
}

// missingOf 计算还缺的必填字段（确定性；不用模型输出）。
func missingOf(fields []formFillField, values, patch map[string]any, mode string) []string {
	merged := make(map[string]any, len(values)+len(patch))
	for key, value := range values {
		merged[key] = value
	}
	for key, value := range patch {
		merged[key] = value
	}
	var missing []string
	for _, field := range fields {
		if !field.Required || field.Sensitive {
			continue
		}
		if field.Fillable != nil && !*field.Fillable {
			continue
		}
		if field.Immutable && mode == "edit" {
			continue
		}
		value, ok := merged[field.Key]
		if !ok || value == nil {
			missing = append(missing, field.Key)
			continue
		}
		if text, ok := value.(string); ok && strings.TrimSpace(text) == "" {
			missing = append(missing, field.Key)
		}
	}
	return missing
}

func jsonTypeMatches(typeName string, value any) bool {
	switch typeName {
	case "object":
		return isMap(value)
	case "array":
		return isSlice(value)
	case "string":
		return isString(value)
	case "number":
		return isNumber(value)
	case "integer":
		number, ok := asFloat(value)
		return ok && math.Trunc(number) == number
	case "boolean":
		_, ok := value.(bool)
		return ok
	case "null":
		return value == nil
	default:
		return true
	}
}

func sameJSONValue(left, right any) bool {
	leftJSON, err1 := json.Marshal(left)
	rightJSON, err2 := json.Marshal(right)
	return err1 == nil && err2 == nil && string(leftJSON) == string(rightJSON)
}

func pointer(path string) string {
	if strings.TrimSpace(path) == "" {
		return "/"
	}
	return path
}

func isMap(value any) bool {
	_, ok := value.(map[string]any)
	return ok
}

func isSlice(value any) bool {
	_, ok := value.([]any)
	return ok
}

func isString(value any) bool {
	_, ok := value.(string)
	return ok
}

func isNumber(value any) bool {
	_, ok := asFloat(value)
	return ok
}

func asFloat(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, true
	case float32:
		return float64(typed), true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case json.Number:
		number, err := typed.Float64()
		return number, err == nil
	default:
		return 0, false
	}
}

func asString(value any) string {
	text, _ := value.(string)
	return text
}
