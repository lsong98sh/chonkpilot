package encodingx_test

import (
	"strings"
	"testing"

	"github.com/lsong98sh/chonkpilot-util/encodingx"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/korean"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/traditionalchinese"
	"golang.org/x/text/transform"
)

func TestNormalize(t *testing.T) {
	cases := map[string]string{
		"":          "auto",
		" AUTO ":    "auto",
		"UTF8":      encodingx.UTF8,
		"utf-16-le": encodingx.UTF16LE,
		"UTF16BE":   encodingx.UTF16BE,
		"cp936":     encodingx.GBK,
		"GB18030":   encodingx.GB18030,
		"sjis":      encodingx.ShiftJIS,
		"shift-jis": encodingx.ShiftJIS,
		"cp950":     encodingx.Big5,
		"euckr":     encodingx.EUCKR,
		"latin-1":   "latin-1",
	}
	for in, want := range cases {
		if got := encodingx.Normalize(in); got != want {
			t.Fatalf("Normalize(%q) = %q，期望 %q", in, got, want)
		}
	}
}

func TestBOMName(t *testing.T) {
	cases := []struct {
		data []byte
		want string
	}{
		{nil, ""},
		{[]byte("abc"), ""},
		{[]byte{0xEF, 0xBB, 0xBF, 'a'}, encodingx.UTF8},
		{[]byte{0xFF, 0xFE, 'a', 0}, encodingx.UTF16LE},
		{[]byte{0xFE, 0xFF, 0, 'a'}, encodingx.UTF16BE},
	}
	for _, c := range cases {
		if got := encodingx.BOMName(c.data); got != c.want {
			t.Fatalf("BOMName(%v) = %q，期望 %q", c.data, got, c.want)
		}
	}
}

func TestDecodeEncodeRoundTrip(t *testing.T) {
	cn := "这是编码测试，包含中文与 abc 123。"
	for _, name := range []string{encodingx.GBK, encodingx.GB18030, encodingx.UTF16LE, encodingx.UTF16BE} {
		raw, err := encodingx.Encode(name, cn, true)
		if err != nil {
			t.Fatalf("Encode(%s): %v", name, err)
		}
		got, err := encodingx.Decode(name, raw)
		if err != nil {
			t.Fatalf("Decode(%s): %v", name, err)
		}
		if got != cn {
			t.Fatalf("%s 往返不一致：%.40q", name, got)
		}
		if strings.HasPrefix(got, "\uFEFF") {
			t.Fatalf("%s 解码后不应保留 BOM", name)
		}
	}

	// UTF-16 不写 BOM。
	raw, err := encodingx.Encode(encodingx.UTF16LE, "abc", false)
	if err != nil {
		t.Fatal(err)
	}
	if encodingx.BOMName(raw) != "" {
		t.Fatalf("withBOM=false 仍写了 BOM：%v", raw)
	}

	if _, err := encodingx.Decode("latin-1", []byte("x")); err == nil {
		t.Fatal("未知编码名应报错")
	}
	if _, err := encodingx.Encode("latin-1", "x", false); err == nil {
		t.Fatal("未知编码名应报错")
	}
}

func TestDecodeAutoAndAutoName(t *testing.T) {
	cn := "中文编码识别测试 全文检索 配置文件"
	gbk := func(s string) []byte {
		b, _, err := transform.Bytes(simplifiedchinese.GBK.NewEncoder(), []byte(s))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	u16 := func(s string, be bool) []byte {
		order := encodingx.UTF16LE
		if be {
			order = encodingx.UTF16BE
		}
		b, err := encodingx.Encode(order, s, true)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	cases := []struct {
		name string
		data []byte
		enc  string
	}{
		{"UTF-8 原样", []byte(cn), encodingx.UTF8},
		{"UTF-16LE BOM", u16(cn, false), encodingx.UTF16LE},
		{"UTF-16BE BOM", u16(cn, true), encodingx.UTF16BE},
		{"GBK", gbk(cn), encodingx.GBK},
	}
	for _, c := range cases {
		text, enc := encodingx.DecodeAuto(c.data)
		if enc != c.enc || text != cn {
			t.Fatalf("%s: DecodeAuto = (%q, %q)，期望 (%q, %q)", c.name, text, enc, cn, c.enc)
		}
	}

	if got := encodingx.AutoName([]byte(cn)); got != "" {
		t.Fatalf("UTF-8 的 AutoName 应为空，得到 %q", got)
	}
	if got := encodingx.AutoName(gbk(cn)); got != encodingx.GBK {
		t.Fatalf("GBK 的 AutoName = %q，期望 %q", got, encodingx.GBK)
	}
	if got := encodingx.AutoName(u16(cn, true)); got != encodingx.UTF16BE {
		t.Fatalf("UTF-16BE 的 AutoName = %q", got)
	}
}

func TestCandidatesAndConfidence(t *testing.T) {
	cn := "中文编码识别测试，包含常见汉字与技术词汇。" // 含全角标点
	data, _, err := transform.Bytes(simplifiedchinese.GBK.NewEncoder(), []byte(cn))
	if err != nil {
		t.Fatal(err)
	}
	cands := encodingx.Candidates(data)
	if len(cands) == 0 {
		t.Fatal("GBK 文本应有候选")
	}
	// 中文文本下 GBK 系（gbk / gb18030）与 Big5/EUC-KR 都能「成功」解码且字符分布相近 → 可能同分；
	// 本包只给候选与分数，最终仲裁由调用方（file_detect 交 LLM / DecodeAuto 按固定顺序）完成。
	var hasGBK bool
	for _, c := range cands {
		if c.Encoding == encodingx.GBK {
			hasGBK = true
		}
	}
	if !hasGBK {
		t.Fatalf("候选应包含 gbk：%+v", cands)
	}
	if cands[0].Score < 0.9 {
		t.Fatalf("中文候选分应接近 1：%+v", cands)
	}
	for i := 1; i < len(cands); i++ {
		if cands[i-1].Score < cands[i].Score {
			t.Fatalf("候选未按分数降序：%+v", cands)
		}
	}
	// 置信度阈值（0.25 / 0.10）按契约断言；真实数据同分时按低置信度，交由调用方裁决。
	if got := encodingx.Confidence([]encodingx.Candidate{{Encoding: "a", Score: 1}, {Encoding: "b", Score: 0.7}}); got != "high" {
		t.Fatalf("分差 0.30 应为 high，得到 %q", got)
	}
	if got := encodingx.Confidence([]encodingx.Candidate{{Encoding: "a", Score: 1}, {Encoding: "b", Score: 0.85}}); got != "medium" {
		t.Fatalf("分差 0.15 应为 medium，得到 %q", got)
	}
	if got := encodingx.Confidence([]encodingx.Candidate{{Encoding: "a", Score: 1}, {Encoding: "b", Score: 0.95}}); got != "low" {
		t.Fatalf("分差 0.05 应为 low，得到 %q", got)
	}
	if got := encodingx.Confidence(nil); got != "low" {
		t.Fatalf("空候选置信度应为 low：%q", got)
	}
}

// TestBestAuto 多语言遗留编码的高置信度识别（D-73）：
// 日 / 韩 / 繁分别靠假名 / 谚文 / 繁体专用字区分；短文本与纯汉字歧义文本必须「不识别」。
func TestBestAuto(t *testing.T) {
	enc := func(e encoding.Encoding, s string) []byte {
		b, _, err := transform.Bytes(e.NewEncoder(), []byte(s))
		if err != nil {
			t.Fatalf("encode: %v", err)
		}
		return b
	}
	cases := []struct {
		name string
		data []byte
		want string
		ok   bool
	}{
		{"UTF-8", []byte("plain utf8 文本 abc"), encodingx.UTF8, true},
		{"GBK 中文", enc(simplifiedchinese.GBK, "这是一个用于测试编码识别的中文文本文件，包含常见汉字。"), encodingx.GB18030, true},
		{"Shift-JIS 日文", enc(japanese.ShiftJIS, "日本語のテストです、カタカナも含みます。"), encodingx.ShiftJIS, true},
		{"Big5 繁体", enc(traditionalchinese.Big5, "繁體中文測試，資料檢索與檔案設定。"), encodingx.Big5, true},
		{"EUC-KR 韩文", enc(korean.EUCKR, "한국어 테스트입니다. 검색과 설정을 포함합니다."), encodingx.EUCKR, true},
		{"过短文本不识别", []byte{0x81, 0x40, 0x82, 0xA0}, "", false},
		{"纯汉字歧义不识别", enc(japanese.ShiftJIS, "日本語文章検索設定変更"), "", false},
	}
	for _, c := range cases {
		got, ok := encodingx.BestAuto(c.data)
		if ok != c.ok {
			t.Logf("%s: candidates=%+v len=%d", c.name, encodingx.Candidates(c.data), len(c.data))
			t.Fatalf("%s: ok=%v，期望 %v（got=%+v）", c.name, ok, c.ok, got)
		}
		if ok && got.Encoding != c.want {
			t.Fatalf("%s: 识别 = %q，期望 %q（score=%.2f）", c.name, got.Encoding, c.want, got.Score)
		}
	}
}

func TestLooksLikeChinese(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want bool
	}{
		{"正常中文", "这是一个用于测试编码识别的中文文本文件", true},
		{"中英混排", "func 初始化() { return 配置 }", true},
		{"少量中文", "abc 配置 xyz", false},
		{"假汉字（Big5 误码）", "羉砰代刚戟浪", false},
		{"日文假名", "これはテストです", false},
		{"韩文", "한국어 테스트", false},
		{"纯 ASCII", "plain ascii text", false},
	}
	for _, c := range cases {
		if got := encodingx.LooksLikeChinese(c.in); got != c.want {
			t.Fatalf("%s: LooksLikeChinese(%q) = %v，期望 %v", c.name, c.in, got, c.want)
		}
	}
}

func TestMisdetectNotGuessedByAutoName(t *testing.T) {
	sjis := func(s string) []byte {
		b, _, err := transform.Bytes(japanese.ShiftJIS.NewEncoder(), []byte(s))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	big5 := func(s string) []byte {
		b, _, err := transform.Bytes(traditionalchinese.Big5.NewEncoder(), []byte(s))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	euckr := func(s string) []byte {
		b, _, err := transform.Bytes(korean.EUCKR.NewEncoder(), []byte(s))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	// 本包只做「候选 + 打分」，不替调用方裁决；中文判据必须能挡住误码。
	for _, c := range []struct {
		name string
		data []byte
	}{
		{"Shift-JIS", sjis("日本語のテスト、カタカナ")},
		{"Big5", big5("繁體中文測試，資料檢索")},
		{"EUC-KR", euckr("한국어 테스트")},
	} {
		s, err := encodingx.Decode(encodingx.GB18030, c.data)
		if err != nil {
			continue
		}
		if encodingx.LooksLikeChinese(s) {
			t.Fatalf("%s 被 GB18030 误解码后不应判为「像中文」：%q", c.name, s)
		}
	}
}

func TestSampleVisibleDisplayName(t *testing.T) {
	if got := encodingx.Sample("a\r\nb", 512); got != "a\nb" {
		t.Fatalf("Sample 应归一换行：%q", got)
	}
	if encodingx.Sample(strings.Repeat("中", 600), 512) != strings.Repeat("中", 512) {
		t.Fatal("Sample 应按 rune 截断")
	}
	if !encodingx.Visible("正常文本 abc") || encodingx.Visible(strings.Repeat("\uFFFD", 10)) {
		t.Fatal("Visible 判定不符")
	}
	if got := encodingx.DisplayName([]byte{0xFF, 0xFE, 'a', 0}); got != "UTF-16LE" {
		t.Fatalf("DisplayName(UTF-16LE) = %q", got)
	}
	if got := encodingx.DisplayName([]byte("abc")); got != "UTF-8" {
		t.Fatalf("DisplayName(ASCII) = %q", got)
	}
	if got := encodingx.DisplayName([]byte{0x61, 0x00, 0x62}); got != "binary" {
		t.Fatalf("DisplayName(NUL) = %q", got)
	}
}
