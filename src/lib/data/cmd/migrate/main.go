// chonkpilot-data-migrate：bbolt prjusr 数据根 → SQLite 目标目录的离线迁移工具。
//
// 用法：
//
//	data-migrate -src <workdir>/.chonkpilot/users/<user> -dst <target-dir> -mode sharded|merged
//
// 源目录布局（现有）：chonkpilot.db + dialogs/dialog-*.db（bbolt）。
// 目标：dst/chonkpilot.db（+ 分库模式 dst/dialogs/*.db）；合库模式所有 dialog 行写同一文件。
// 可重复执行（按主键 upsert）；应用需先停止（源 bbolt 只读打开）。
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/chonkpilot/chonkpilot-data"
)

func main() {
	src := flag.String("src", "", "源 prjusr 目录或 chonkpilot.db（bbolt）")
	dst := flag.String("dst", "", "目标目录（SQLite 输出）")
	mode := flag.String("mode", "sharded", "sharded | merged")
	batch := flag.Int("batch", 500, "批量事务行数")
	flag.Parse()
	if *src == "" || *dst == "" {
		flag.Usage()
		os.Exit(2)
	}
	m := strings.ToLower(strings.TrimSpace(*mode))
	if m != "sharded" && m != "merged" {
		fatal("mode 必须是 sharded 或 merged")
	}
	info, err := os.Stat(*src)
	if err != nil {
		fatal("源不存在: %v", err)
	}
	srcDB := *src
	dialogDir := filepath.Join(filepath.Dir(*src), "dialogs")
	if info.IsDir() {
		srcDB = filepath.Join(*src, "chonkpilot.db")
		dialogDir = filepath.Join(*src, "dialogs")
	}
	if _, err := os.Stat(srcDB); err != nil {
		fatal("源库不存在: %v", err)
	}
	if err := os.MkdirAll(*dst, 0o700); err != nil {
		fatal("创建目标目录: %v", err)
	}
	dstDB := filepath.Join(*dst, "chonkpilot.db")

	progress := func(table string, done, total int) {
		fmt.Fprintf(os.Stderr, "  %-24s %d/%d\n", table, done, total)
	}

	fmt.Printf("迁移主库 %s -> %s\n", srcDB, dstDB)
	res, err := data.MigrateBoltToSQLite(data.MigrateOptions{
		SrcDBPath: srcDB,
		DstDBPath: dstDB,
		Layer:     data.LayerPrjUsr,
		Scope:     data.Scope{Layer: data.LayerPrjUsr},
		Batch:     *batch,
		Progress:  progress,
	})
	if err != nil {
		fatal("主库迁移失败: %v", err)
	}
	fmt.Printf("主库完成: rows=%d skipped=%d\n", res.Rows, res.Skipped)

	entries, err := os.ReadDir(dialogDir)
	if err != nil {
		if os.IsNotExist(err) {
			fmt.Println("无 dialogs 目录，跳过对话库")
			return
		}
		fatal("读取 dialogs: %v", err)
	}
	dialogs := 0
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		id, ok := data.DialogIDFromFile(e.Name())
		if !ok {
			continue
		}
		srcDialog := filepath.Join(dialogDir, e.Name())
		var (
			dstDialog string
			scope     data.Scope
		)
		if m == "merged" {
			dstDialog = dstDB
			scope = data.Scope{Layer: data.LayerDialog, DialogID: id}
		} else {
			dstDialog = filepath.Join(filepath.Dir(dstDB), "dialogs", data.DialogFileName(id))
			scope = data.Scope{Layer: data.LayerDialog}
		}
		fmt.Printf("迁移对话 %s -> %s (scope=%s)\n", srcDialog, dstDialog, scope.Key())
		r, err := data.MigrateBoltToSQLite(data.MigrateOptions{
			SrcDBPath: srcDialog,
			DstDBPath: dstDialog,
			Layer:     data.LayerDialog,
			Scope:     scope,
			Batch:     *batch,
			Progress:  progress,
		})
		if err != nil {
			fatal("对话 %s 迁移失败: %v", id, err)
		}
		fmt.Printf("对话 %s 完成: rows=%d skipped=%d\n", id, r.Rows, r.Skipped)
		dialogs++
	}
	fmt.Printf("全部完成: dialogs=%d\n", dialogs)
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "ERROR: "+format+"\n", args...)
	os.Exit(1)
}
