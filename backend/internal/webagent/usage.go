package webagent

// SumUsage 递归合并两次 chat completion 的 usage 对象：数值字段相加，
// 嵌套对象递归相加，非数值字段仅在缺失时保留（bool 不参与相加）。
// 多轮工具调用需要把每一轮的 usage 累加起来再记账。
func SumUsage(total, part map[string]any) map[string]any {
	if len(part) == 0 {
		return total
	}
	out := make(map[string]any, len(total)+len(part))
	for k, v := range total {
		out[k] = v
	}
	for k, v := range part {
		if nested, ok := v.(map[string]any); ok {
			existing, _ := out[k].(map[string]any)
			out[k] = SumUsage(existing, nested)
			continue
		}
		if num, ok := v.(float64); ok {
			if cur, ok := out[k].(float64); ok {
				out[k] = cur + num
			} else if _, exists := out[k]; !exists {
				out[k] = num
			}
			continue
		}
		if _, exists := out[k]; !exists {
			out[k] = v
		}
	}
	return out
}
