// Package argv 提供命令行字符串拆分（split command line），供 plugin.ini 启动行与
// executor 参数解析复用。只做词法拆分，不解析 shell 语义（无转义、无变量展开）。
package argv
