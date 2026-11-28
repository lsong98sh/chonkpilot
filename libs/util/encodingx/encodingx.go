package encodingx

import (
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/korean"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/traditionalchinese"
	xunicode "golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"
)

// 规范编码名（小写）。
const (
	UTF8     = "utf-8"
	UTF16LE  = "utf-16le"
	UTF16BE  = "utf-16be"
	GBK      = "gbk"
	GB18030  = "gb18030"
	ShiftJIS = "shift_jis"
	Big5     = "big5"
	EUCKR    = "euc-kr"
)

// minCommonShare 「像中文」判据：非 ASCII 词字符中命中常用汉字的占比下限。
// 实测：正常中文文本 ≈0.94；Big5 误码 ≈0.50、EUC-KR 误码 ≈0.33、SJIS 误码 0 → 取 0.7 分界。
const minCommonShare = 0.7

// minCommonHan 常用字命中数下限（避免极短文件被偶然命中）。
const minCommonHan = 3

// legacyEncodings 参与候选打分的遗留编码（顺序 = 并列时的优先次序）。
func legacyEncodings() []struct {
	name string
	enc  encoding.Encoding
} {
	return []struct {
		name string
		enc  encoding.Encoding
	}{
		{GBK, simplifiedchinese.GBK},
		{GB18030, simplifiedchinese.GB18030},
		{ShiftJIS, japanese.ShiftJIS},
		{Big5, traditionalchinese.Big5},
		{EUCKR, korean.EUCKR},
	}
}

// Normalize 归一编码名：大小写 / 连字符 / 下划线 / 常见别名（cp936→gbk、sjis→shift_jis 等）。
// 空串与 "auto" 归一为 "auto"；未知名按小写去空白返回。
func Normalize(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	s = strings.ReplaceAll(s, "_", "-")
	switch s {
	case "", "auto":
		return "auto"
	case "utf8", "utf-8":
		return UTF8
	case "utf16", "utf16le", "utf-16le", "utf-16-le":
		return UTF16LE
	case "utf16be", "utf-16be", "utf-16-be":
		return UTF16BE
	case "gbk", "cp936":
		return GBK
	case "gb18030":
		return GB18030
	case "shift-jis", "shiftjis", "sjis", "cp932":
		return ShiftJIS
	case "big5", "cp950":
		return Big5
	case "euckr", "euc-kr":
		return EUCKR
	}
	return s
}

// BOMName 返回数据开头 BOM 对应的编码名（"utf-8" / "utf-16le" / "utf-16be"；无 BOM → ""）。
func BOMName(data []byte) string {
	if len(data) >= 3 && data[0] == 0xEF && data[1] == 0xBB && data[2] == 0xBF {
		return UTF8
	}
	if len(data) >= 2 {
		if data[0] == 0xFF && data[1] == 0xFE {
			return UTF16LE
		}
		if data[0] == 0xFE && data[1] == 0xFF {
			return UTF16BE
		}
	}
	return ""
}

// Decode 按编码名解码为字符串。UTF-8 原样返回（不剥 BOM，由调用方决定）；
// UTF-16 剥 BOM 后按对应字节序解码；其余走 x/text 解码器。未知编码名 → error。
func Decode(name string, data []byte) (string, error) {
	switch n := Normalize(name); n {
	case UTF8:
		return string(data), nil
	case UTF16LE, UTF16BE:
		order := xunicode.LittleEndian
		if n == UTF16BE {
			order = xunicode.BigEndian
		}
		dec := xunicode.UTF16(order, xunicode.IgnoreBOM).NewDecoder()
		s, _, err := transform.String(dec, string(stripUTF16BOM(data)))
		return s, err
	default:
		for _, e := range legacyEncodings() {
			if e.name != n {
				continue
			}
			s, _, err := transform.String(e.enc.NewDecoder(), string(data))
			return s, err
		}
	}
	return "", fmt.Errorf("unsupported encoding: %s", name)
}

// Encode 按编码名把字符串编码为字节。UTF-8 原样（BOM 由调用方决定）；
// UTF-16 按 withBOM 决定是否写 BOM；其余走 x/text 编码器。未知编码名 → error。
func Encode(name, s string, withBOM bool) ([]byte, error) {
	switch n := Normalize(name); n {
	case UTF8:
		return []byte(s), nil
	case UTF16LE, UTF16BE:
		order, policy := xunicode.LittleEndian, xunicode.IgnoreBOM
		if n == UTF16BE {
			order = xunicode.BigEndian
		}
		if withBOM {
			policy = xunicode.UseBOM
		}
		b, _, err := transform.Bytes(xunicode.UTF16(order, policy).NewEncoder(), []byte(s))
		return b, err
	default:
		for _, e := range legacyEncodings() {
			if e.name != n {
				continue
			}
			b, _, err := transform.Bytes(e.enc.NewEncoder(), []byte(s))
			return b, err
		}
	}
	return nil, fmt.Errorf("unsupported encoding: %s", name)
}

// IsUTF8Text 判断数据是否为严格合法 UTF-8 且不含 NUL（供「写入用 auto 编码」判断）。
func IsUTF8Text(data []byte) bool {
	if !utf8.Valid(data) {
		return false
	}
	for _, b := range data {
		if b == 0 {
			return false
		}
	}
	return true
}

// Candidate 是一个编码候选及其得分。
type Candidate struct {
	Encoding string  `json:"encoding"`
	Score    float64 `json:"score"`
}

// Candidates 给出数据全部可解码的候选编码（UTF-8 仅在严格合法时出现），
// 按得分降序（同分按编码名升序）。解码报错的候选不出现。
func Candidates(data []byte) []Candidate {
	var out []Candidate
	if utf8.Valid(data) {
		out = append(out, Candidate{UTF8, score(string(data))})
	}
	for _, e := range legacyEncodings() {
		s, _, err := transform.String(e.enc.NewDecoder(), string(data))
		if err != nil {
			continue
		}
		out = append(out, Candidate{e.name, score(s)})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].Encoding < out[j].Encoding
	})
	return out
}

// Confidence 依据前两名分差给出置信度（high / medium / low）。
func Confidence(cands []Candidate) string {
	if len(cands) == 0 {
		return "low"
	}
	if len(cands) == 1 {
		return "high"
	}
	delta := cands[0].Score - cands[1].Score
	switch {
	case delta >= 0.25:
		return "high"
	case delta >= 0.10:
		return "medium"
	}
	return "low"
}

// ── 多语言遗留编码识别（D-73：Shift-JIS / Big5 / EUC-KR）──────────────
//
// 与 Candidates 的区别：这里按**编码特有的文字信号**打分（假名 / 谚文 / 繁体专用字），
// 而不是通用「替换符 + CJK 占比」——后者无法区分「GBK 误码出的假汉字」与真实日 / 韩 / 繁文本。
// 只有**唯一高分且分差足够**才采纳；否则返回 ok=false，由调用方保持原字节（宁可不识别）。

const (
	// minAutoScore 采纳下限：低于它一律不识别（宁可保持原字节）。
	minAutoScore = 0.6
	// minAutoDelta 与次名的分差下限：太接近说明无法区分（如纯汉字文本）。
	minAutoDelta = 0.12
	// minAutoRunes 参与判定的最少字符数：过短文本统计不可靠，一律不识别。
	minAutoRunes = 8
)

// BestAuto 高置信度识别遗留编码。
//
// 返回 ok=false 表示「不足以判定」（调用方应保持原字节或使用显式配置的编码）；
// 严格合法 UTF-8 恒返回 ("utf-8", ok=true)。
func BestAuto(data []byte) (Candidate, bool) {
	if utf8.Valid(data) {
		return Candidate{Encoding: UTF8, Score: 1}, true
	}
	// 只保留互斥候选：GB18030 已覆盖 GBK，故不重复计入（避免同族并列）。
	type cand struct {
		name  string
		score float64
		runes int
	}
	var out []cand
	for _, e := range legacyEncodings() {
		if e.name == GBK {
			continue
		}
		s, _, err := transform.String(e.enc.NewDecoder(), string(data))
		if err != nil || strings.ContainsRune(s, unicode.ReplacementChar) {
			// 出现替换符 = 该编码下字节序列非法（x/text 对非法序列不报错而是替换），
			// 直接排除，避免「大量非法字节被解成谚文 / 假名」冒充高置信度。
			continue
		}
		sc, n := detectScore(e.name, s)
		out = append(out, cand{e.name, sc, n})
	}
	if len(out) == 0 {
		return Candidate{}, false
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].score != out[j].score {
			return out[i].score > out[j].score
		}
		return out[i].name < out[j].name
	})
	top := out[0]
	if top.runes < minAutoRunes || top.score < minAutoScore {
		return Candidate{}, false
	}
	if len(out) > 1 {
		if top.score-out[1].score < minAutoDelta {
			return Candidate{}, false
		}
		// 同分（如 GB18030 与 Big5 对同一段纯符号文本）已由上面的分差拦截。
	}
	return Candidate{Encoding: top.name, Score: top.score}, true
}

// detectScore 按编码特有的文字信号给解码结果打分（0~1），并返回参与统计的字符数。
//
//	Shift-JIS：假名（含半角）占比是强信号；
//	EUC-KR   ：谚文占比是强信号；
//	Big5     ：繁体专用字占比（与 GBK 误码的「生僻假汉字」区分）；
//	GB18030  ：简体常用字占比（共用 commonHanSet）。
func detectScore(name, s string) (float64, int) {
	if s == "" {
		return 0, 0
	}
	var total, bad, kana, hangul, han, trad, simp int
	for _, r := range s {
		total++
		switch {
		case r == unicode.ReplacementChar:
			bad++
		case unicode.Is(unicode.Hiragana, r), unicode.Is(unicode.Katakana, r), r >= 0xFF61 && r <= 0xFF9F:
			kana++
		case unicode.Is(unicode.Hangul, r):
			hangul++
		case unicode.Is(unicode.Han, r):
			han++
			if _, ok := tradOnlyHanSet[r]; ok {
				trad++
			}
			if _, ok := commonHanSet[r]; ok {
				simp++
			}
		}
	}
	if total == 0 {
		return 0, 0
	}
	valid := float64(total-bad) / float64(total)
	cjk := float64(kana+hangul+han) / float64(total)
	signal := func(n, denom int) float64 {
		if denom == 0 {
			return 0
		}
		return float64(n) / float64(denom)
	}
	// 有效性取平方：解码出大量 U+FFFD 的候选必须被显著压低（否则会与真候选贴近）。
	base := valid * valid
	switch Normalize(name) {
	case ShiftJIS:
		return base * (0.8*signal(kana, kana+han) + 0.2*cjk), total
	case EUCKR:
		return base * (0.8*signal(hangul, hangul+han) + 0.2*cjk), total
	case Big5:
		return base * (0.8*signal(trad, han) + 0.2*cjk), total
	default: // GB18030（含 GBK）
		return base * (0.8*signal(simp, han) + 0.2*cjk), total
	}
}

// tradOnlyHan 是「仅繁体存在」的常用汉字（简体写法不同）。
// 只用于区分 Big5 与 GBK 误码，不含简繁同形字（如 中 / 文 / 用 / 行）。
const tradOnlyHan = "這個們時間說對國學會來後裡麼樣開關實現發經過還進種電話車門問題見覺聽讀寫語詞義" +
	"務動員團結構築檢測資網檔案設預環錯誤訊連線執應產專項數據庫記錄刪儲匯轉換編碼偵顯圖點選" +
	"單確認幫於頁籤視畫處憶軟瀏覽終務繁體試測檔"

// tradOnlyHanSet = tradOnlyHan 的 rune 集合（只读）。
var tradOnlyHanSet = func() map[rune]struct{} {
	m := make(map[rune]struct{}, 128)
	for _, r := range tradOnlyHan {
		m[r] = struct{}{}
	}
	return m
}()

// Sample 截取用于人工 / LLM 判断的样本（按 rune 截断，避免切碎多字节字符）。
func Sample(s string, maxRunes int) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	rs := []rune(s)
	if len(rs) > maxRunes {
		rs = rs[:maxRunes]
	}
	return string(rs)
}

// Visible 判断解码结果是否「可读」：替换符数量少于文本 rune 数的一半。
func Visible(s string) bool {
	n := utf8.RuneCountInString(s)
	if n == 0 {
		return false
	}
	return strings.Count(s, "\uFFFD")*2 < n
}

// DecodeAuto 自动解码：UTF-16 BOM → 严格 UTF-8 → 依次尝试 GBK / Shift-JIS / Big5 / EUC-KR
// （首个可读即采用）→ 兜底原样返回。第二个返回值 = 识别到的编码名。
func DecodeAuto(data []byte) (string, string) {
	if n := BOMName(data); n == UTF16LE || n == UTF16BE {
		if s, err := Decode(n, data); err == nil {
			return s, n
		}
	}
	if utf8.Valid(data) {
		return string(data), UTF8
	}
	for _, n := range []string{GBK, ShiftJIS, Big5, EUCKR} {
		if s, err := Decode(n, data); err == nil && Visible(s) {
			return s, n
		}
	}
	return string(data), UTF8
}

// AutoName 返回「回写时应使用的编码名」（识别顺序与 DecodeAuto 一致）：
// UTF-16 BOM → 对应 utf-16xx；严格 UTF-8 / 无法识别 → ""（表示原样 UTF-8 写回）。
func AutoName(data []byte) string {
	if n := BOMName(data); n == UTF16LE || n == UTF16BE {
		if _, err := Decode(n, data); err == nil {
			return n
		}
	}
	if utf8.Valid(data) {
		return ""
	}
	for _, n := range []string{GBK, ShiftJIS, Big5, EUCKR} {
		if s, err := Decode(n, data); err == nil && Visible(s) {
			return n
		}
	}
	return ""
}

// DisplayName 返回显示用编码名（UTF-16LE/BE / UTF-8 / binary）：
// 无 BOM 时按前 1KB 是否含 NUL 区分 UTF-8 与二进制（沿用文件域既有口径）。
func DisplayName(data []byte) string {
	switch BOMName(data) {
	case UTF16LE:
		return "UTF-16LE"
	case UTF16BE:
		return "UTF-16BE"
	}
	n := len(data)
	if n > 1024 {
		n = 1024
	}
	for _, b := range data[:n] {
		if b == 0 {
			return "binary"
		}
	}
	return "UTF-8"
}

// LooksLikeChinese 判定解码结果是否像中文：非 ASCII 词字符（汉字 / 假名 / 谚文）中，
// 命中常用汉字的占比 ≥ minCommonShare 且命中数 ≥ minCommonHan。
// 误判编码得到的「假汉字」绝大多数是生僻字，据此可把日 / 韩 / 繁等误码挡在门外。
func LooksLikeChinese(s string) bool {
	var words, common int
	for _, r := range s {
		if !isCJKWord(r) {
			continue
		}
		words++
		if _, ok := commonHanSet[r]; ok {
			common++
		}
	}
	return words > 0 && common >= minCommonHan && float64(common)/float64(words) >= minCommonShare
}

// score 给解码结果打分（0~1）：U+FFFD 越少、CJK（汉字/假名/谚文）占比越高分越高。
func score(s string) float64 {
	if s == "" {
		return 0
	}
	var total, bad, cjk, halfKana int
	for _, r := range s {
		total++
		switch {
		case r == unicode.ReplacementChar:
			bad++
		case unicode.Is(unicode.Han, r), unicode.Is(unicode.Hiragana, r),
			unicode.Is(unicode.Katakana, r), unicode.Is(unicode.Hangul, r):
			cjk++
		case r >= 0xFF61 && r <= 0xFF9F: // 半角片假名：Shift-JIS 的强线索
			halfKana++
		}
	}
	out := 0.5*float64(total-bad)/float64(total) + 0.5*float64(cjk)/float64(total)
	if halfKana > 0 {
		out += 0.05 * float64(halfKana) / float64(total)
	}
	if out > 1 {
		out = 1
	}
	return out
}

// stripUTF16BOM 去掉 UTF-16 BOM（解码用 IgnoreBOM 时防双 BOM）。
func stripUTF16BOM(data []byte) []byte {
	if len(data) >= 2 && ((data[0] == 0xFF && data[1] == 0xFE) || (data[0] == 0xFE && data[1] == 0xFF)) {
		return data[2:]
	}
	return data
}

// isCJKWord 是否为参与「像中文」判据的字符：汉字 / 假名 / 谚文（标点符号不计）。
func isCJKWord(r rune) bool {
	switch {
	case r >= 0x4E00 && r <= 0x9FFF: // CJK 统一汉字
		return true
	case r >= 0x3040 && r <= 0x30FF: // 平假名 / 片假名
		return true
	case r >= 0xAC00 && r <= 0xD7A3: // 谚文音节
		return true
	}
	return false
}

// commonHan 高频常用汉字（简体，约 700 字，覆盖日常/技术文本的大部分非 ASCII 字符）。
// 只用于「是否像中文」的判据，不作为分词依据。
const commonHan = "的一是不了人我在有他这为之大来以个中上们到说国和地也子时道出而要于就下得可你年生自会那后能对着事其里所去行过家十用发天如然作方成者多日都三小军二无同么经法当起与好看学进种将还分此心前面又定见只主没公从" +
	"问但最重并物手应战向头文体政美相见被利什等产或新己制身果加西斯月话合回特代内信表化老给世位次度门任常先海通教儿原东声提立及比员解水名真论处走义各入几口认条平系气题活尔更别打女变四神总何电数安少报才结反受目太量再感建务做接必场件计管期市直德资命山金指克许统区保至队形社便空决治展马科司五基眼书非则听白却界达光放强即像难且权思王象完设式色路记南品住告类求据程北边死张该交规万取拉格望觉术领共确传师观清今切院让识候带导争运笑飞风步改收根干造言联持组每济车亲极林服快办议往元英士证近失转夫令准布始怎呢存未远叫台单影具罗字爱击流备兵连调深商算质团集百需价花党华城石级整府离况亚请技际约示复病息究线似官火断精满支视消越器容照须九增研写称企八功吗包片史委乎查轻易早曾除农找装广显吧阿李标谈吃图念六引历首医局突专费号尽另周较注语仅考落青随选列武红响虽推势参希古众构房半节土投某案黑维革划敌致陈律足态护七兴派孩验责营星够章音跟志底站严巴例防族供效续施留讲型料终答紧黄绝奇察母京段依批群项故按河米围江织害斗双境客纪采举杀攻父苏密低朝友诉止细愿千值仍男钱破网热助倒育属坐帝限船脸职速刻乐否刚威毛状率甚独球般普怕弹校苦创假久错承印晚兰试股拿脑预谁益阳若哪微尼继送急血惊伤素药适波夜省初喜卫源食险待述陆习置居劳财环排福纳欢雷警获模充负云停木游龙树疑层冷洲冲射略范竟句室异激汉村哈策演简卡罪判担州静退既衣您宗积余痛检差富灵协角占配征修皮挥胜降阶审沉坚善妈刘读超免压银买皇养伊怀执副乱抗犯追帮宣佛岁航优怪香著田铁控税左右份穿艺背阵草脚概恶块顿敢守酒岛托央户烈洋哥索胡款靠评版宝座释景顾弟登货互付伯慢欧换闻危忙核暗姐介坏讨丽良序升监临亮露永呼味野架域沙掉括舰鱼杂误湾吉减编楚肯测败屋跑梦散温困剑渐封救贵枪缺楼县尚毫移娘朋画班智亦耳恩短掌恐遗固席松秘谢鲁遇康虑幸均销钟诗藏赶剧票损忽巨炮旧端探湖录叶春乡附吸予礼港雨呀板庭妇归睛饭额含顺输摇招婚脱补谓督毒油疗旅泽材灭逐莫笔亡鲜词圣择寻厂睡博勒烟授诺伦岸奥唐卖俄炸载洛健堂旁宫喝借君禁阴园谋宋避抓荣姑孙逃牙束跳顶玉镇雪午练迫爷篇肉嘴馆遍凡础洞卷坦牛宁纸诸训私庄祖丝翻暴森塔默握戏隐熟骨访弱蒙歌店鬼软典欲萨伙遭盘爸扩盖弄雄稳忘亿刺拥徒姆杨齐赛趣曲刀床迎冰虚玩析窗醒妻透购替塞努休虎扬途侵刑绿兄迅套贸毕唯谷轮库迹尤竞街促延震弃甲伟麻川申缓潜闪售灯针哲络抵朱埃抱鼓植纯夏忍页杰筑折郑贝尊吴秀混臣雅振染盛怒舞圆搞狂措姓残秋培迷诚宽宇猛摆梅毁伸摩盟末乃悲拍丁赵硬麦蒋操耶阻订彩抽赞魔纷沿喊违妹浪汇币丰蓝殊献桌啦瓦莱援译夺汽烧距裁偏符勇触课敬哭懂墙袭召罚侠厅拜巧侧韩冒债曼融惯享戴童犹乘挂奖绍厚纵障讯涉彻刊丈爆乌役描洗玛患妙镜唱烦签仙彼弗症仿倾牌陷鸟轰咱菜闭奋庆撤泪茶疾缘播朗杜奶季丹狗尾仪偷奔珠虫驻孔宜艾桥淡翼恨繁寒伴叹旦愈潮粮缩罢聚径恰挑袋灰捕徐珍幕映裂泰隔启尖忠累炎暂估泛荒偿横拒瑞忆孤鼻闹羊呆厉衡胞零穷舍码赫婆魂灾洪腿胆津俗辩胸晓劲贫仁偶辑邦恢赖圈摸仰润堆碰艇稍迟辆废净凶署壁御奉旋冬矿抬蛋晨伏吹鸡倍糊秦盾杯租骑乏隆诊奴摄丧污渡旗甘耐凭扎抢绪粗肩梁幻菲皆碎宙叔岩荡综爬荷悉蒂返井壮薄悄扫敏碍殖详迪矛霍允幅撒剩凯颗骂赏液番箱贴漫酸郎腰舒眉忧浮辛恋餐吓挺励辞艘键伍峰尺昨黎辈贯侦滑券崇扰宪绕趋慈乔阅汗枝拖墨胁插箭腊粉泥氏彭拔骗凤慧媒佩愤扑龄驱惜豪掩兼跃尸肃帕驶堡届欣惠册储飘桑闲惨洁踪勃宾频仇磨递邪撞拟滚奏巡颜剂绩贡疯坡瞧截燃焦殿伪柳锁逼颇昏劝呈搜勤戒驾漂饮曹朵仔柔俩孟腐幼践籍牧凉牲佳娜浓芳稿竹腹跌逻垂遵脉貌柏狱猜怜惑陶兽帐饰贷昌叙躺钢沟寄扶铺邓寿惧询汤盗肥尝匆辉奈扣廷澳嘛董迁凝慰厌脏腾幽怨鞋丢埋泉涌辖躲晋紫艰魏吾慌祝邮吐狠鉴曰械咬邻赤挤弯椅陪割揭韦悟聪雾锋梯猫祥阔誉筹丛牵鸣沈阁穆屈旨袖猎臂蛇贺柱抛鼠瑟戈牢逊迈欺吨琴衰瓶恼燕仲诱狼池疼卢仗冠粒遥吕玄尘冯抚浅敦纠钻晶岂峡苍喷耗凌敲菌赔涂粹扁亏寂煤熊恭湿循暖糖赋抑秩帽哀宿踏烂袁侯抖夹昆肝擦猪炼恒慎搬纽纹玻渔磁铜齿跨押怖漠疲叛遣兹祭醉拳弥斜档稀捷肤疫肿豆削岗晃吞宏癌肚隶履涨耀扭坛拨沃绘伐堪仆郭牺歼墓雇廉契拼惩捉覆刷劫嫌瓜歇雕闷乳串娃缴唤赢莲霸桃妥瘦搭赴岳嘉舱俊址庞耕锐缝悔邀玲惟斥宅添挖呵讼氧浩羽斤酷掠妖祸侍乙妨贪挣汪尿莉悬唇翰仓轨枚盐览傅帅庙芬屏寺胖璃愚滴疏萧姿颤丑劣柯寸扔盯辱匹俱辨饿蜂哦腔郁溃谨糟葛苗肠忌溜鸿爵鹏鹰笼丘桂滋聊挡纲肌茨壳痕碗穴膀卓贤卧膜毅锦欠哩函茫昂薛皱夸豫胃舌剥傲拾"

// commonHanSet = commonHan 的 rune 集合（常量表派生，只读）。
var commonHanSet = func() map[rune]struct{} {
	m := make(map[rune]struct{}, 720)
	for _, r := range commonHan {
		m[r] = struct{}{}
	}
	return m
}()
