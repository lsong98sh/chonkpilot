<template>
  <!-- 扩展内容视图（resource）：布局 extension-layout 的一个固定页签；实现见 ExtensionAssetView。 -->
  <ExtensionAssetView asset-kind="resource" label-key="fileTree.ext_tab_resource" />
</template>

<script setup>
import ExtensionAssetView from './ExtensionAssetView.vue'

defineOptions({ name: 'ExtResourceView' })
</script>
