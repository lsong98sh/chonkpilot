<template>
  <!-- 扩展内容视图（tool）：布局 extension-layout 的一个固定页签；实现见 ExtensionAssetView。 -->
  <ExtensionAssetView asset-kind="tool" label-key="fileTree.ext_tab_tool" />
</template>

<script setup>
import ExtensionAssetView from './ExtensionAssetView.vue'

defineOptions({ name: 'ExtToolView' })
</script>
