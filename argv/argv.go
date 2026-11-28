package argv

import (
	"errors"
	"strings"
)

// ErrUnbalancedQuote 是双引号未闭合的错误文案（unbalanced quote）。
const ErrUnbalancedQuote = "unbalanced quote: 双引号未闭合"

// Split 按空白拆分命令行（split command line）：空格与制表符为分隔符；双引号内保持整段并
// 剥离引号（引号内的空白不切分）；单引号不做分组，按字面字符处理；未闭合的双引号返回
// ErrUnbalancedQuote。空输入 / 只有空白 → 空结果（非 nil 判定用 len）。
func Split(s string) ([]string, error) {
	var (
		fields  []string
		cur     strings.Builder
		inQuote bool
	)
	flush := func() {
		if cur.Len() > 0 {
			fields = append(fields, cur.String())
			cur.Reset()
		}
	}
	for _, r := range s {
		switch {
		case r == '"':
			inQuote = !inQuote
		case !inQuote && (r == ' ' || r == '\t'):
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	if inQuote {
		return nil, errors.New(ErrUnbalancedQuote)
	}
	flush()
	return fields, nil
}
