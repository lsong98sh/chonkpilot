package mqmatch

import "strings"

// Split 按 '.' 把主题切成段（split / segments）；空主题 → nil（零段）。
func Split(subject string) []string {
	if subject == "" {
		return nil
	}
	return strings.Split(subject, ".")
}

// MatchTokens 判定 subject 段序列是否命中 pattern 段序列（match tokens / recursive）。
//
// `>` 命中任意剩余段（含零段）；`*` 命中恰好一段；其余段按字面相等比较。
// pattern 为空 → 仅当 subject 也为空时命中。
func MatchTokens(pattern, subject []string) bool {
	if len(pattern) == 0 {
		return len(subject) == 0
	}
	switch pattern[0] {
	case ">":
		return true
	case "*":
		return len(subject) > 0 && MatchTokens(pattern[1:], subject[1:])
	default:
		return len(subject) > 0 && pattern[0] == subject[0] && MatchTokens(pattern[1:], subject[1:])
	}
}

// Match 判定 subject 是否命中 pattern（match / topic）。例：
//
//	Match("a.*.c", "a.b.c") == true
//	Match("a.>",   "a.b.c") == true
//	Match("a.*", "a")       == false（`*` 需要恰好一段）
func Match(pattern, subject string) bool {
	return MatchTokens(Split(pattern), Split(subject))
}
