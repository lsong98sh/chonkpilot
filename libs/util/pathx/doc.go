// Package pathx 是路径字符串的纯函数工具箱（path resolve / clean / logical path），
// 语义逐字对齐 chonkpilot 主仓 core/paths 的「纯字符串」子集。
//
// 本包刻意**不含**有状态 / IO 部分：不缓存临时目录根、不做 TempRoot/SetTempRoot、
// 不做 SweepStaleReturnFiles 之类的文件系统清理；临时根由调用方以参数传入
// （见 Resolve）。唯一的系统读取是 ExpandHome 内的用户主目录查询。
package pathx
