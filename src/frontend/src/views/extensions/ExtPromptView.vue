<template>
  <!-- 扩展内容视图（prompt）：布局 extension-layout 的一个固定页签；实现见 ExtensionAssetView。 -->
  <ExtensionAssetView asset-kind="prompt" label-key="fileTree.ext_tab_prompt" />
</template>

<script setup>
import ExtensionAssetView from './ExtensionAssetView.vue'

defineOptions({ name: 'ExtPromptView' })
</script>
