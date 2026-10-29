/**
 * 平台基座自用消息键（framework 分片）。
 *
 * 消息面**单源**仍在 `framework/host/src/core/msgkeys`（`genmsg` 生成 Go 常量），
 * 主仓 `src/frontend/src/events/msgkeys.js` 仍是**全量** JS 产物；本文件只镜像
 * framework 组件实际读到的少数键（窗口 resize 命中字段），避免 framework 反向依赖主仓。
 * 漂移由主仓 `test/frameworkShardParity.test.js` 断言（逐键等值）。
 */

/** gui.window.resize 字段键。 */
export const GuiWindowResizeKeys = {
  hit: 'hit',
}
