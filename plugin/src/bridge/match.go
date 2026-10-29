package bridge

import "github.com/lsong98sh/chonkpilot-util/mqmatch"

// matchSubject 判定 subject 是否命中 pattern（`>` 任意剩余多段 / `*` 恰好一段）。
func matchSubject(pattern, subject string) bool {
	return mqmatch.Match(pattern, subject)
}
