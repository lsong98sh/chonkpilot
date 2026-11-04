// 窗口最大化状态 composable（2026-11-04）：frameless 主窗口「是否最大化」的统一跟踪。
//
// 状态源（与 WindowControls 原实现同口径）：
//   - 初始 + window resize 时查 `gui.window.status{command:null}`（宿主 GetWindowPlacement 精确值）；
//   - 订阅 `window-maximized-changed` 广播（gui.window.status{command:'maximize'} 切换后同步）。
//   Win+Up / 贴靠等系统级切换由 resize 事件兜底同步。
//
// 消费方：WindowControls（图标切换）、WindowResizeHandles / ChonkTopBar（最大化时禁用
// resize/move 命中发送——宿主侧 StartResize 亦有权威拦截，见 window.go 2026-11-04）。
import { onMounted, onUnmounted, ref } from 'vue'
import mq from '../../utils/mq'
import { EventNames } from '../../events/event-names'

export function useWindowMaximized() {
  const isMaximized = ref(false)

  async function syncMaximizeState() {
    try {
      const env = await mq.emit(EventNames.guiWindowStatus, { command: null })
      const r = env && env.backend && env.backend.result
      if (r && typeof r.maximized === 'boolean') isMaximized.value = r.maximized
    } catch (_) { /* 忽略 */ }
  }

  const _unsubs = []
  onMounted(() => {
    syncMaximizeState()
    window.addEventListener('resize', syncMaximizeState)
    _unsubs.push(mq.on(EventNames.windowMaximizedChanged, (data) => {
      if (data && typeof data.maximized === 'boolean') isMaximized.value = data.maximized
    }))
  })
  onUnmounted(() => {
    window.removeEventListener('resize', syncMaximizeState)
    _unsubs.forEach((fn) => fn())
    _unsubs.length = 0
  })

  return { isMaximized, syncMaximizeState }
}
