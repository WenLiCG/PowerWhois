<template>
    <q-btn v-if="canFormat" flat dense no-caps color="primary" :label="formatted ? '查看原文' : '格式化预览'"
        :aria-pressed="Boolean(formatted)" @click="togglePreview" />
    <small v-if="formatted" class="q-ml-sm">仅预览，复制保留原文</small>
    <pre class="raw-response-box">{{ formatted || raw || "无原始响应" }}</pre>
</template>

<script setup>
import { computed, ref, watch } from "vue";

const props = defineProps({ raw: String });
const formatted = ref("");
const invalid = ref(false);
const canFormat = computed(() => !invalid.value && props.raw?.length <= 262144 && /^\s*[[{]/.test(props.raw));
watch(() => props.raw, () => {
    formatted.value = "";
    invalid.value = false;
});

function togglePreview() {
    if (formatted.value) {
        formatted.value = "";
        return;
    }
    try {
        formatted.value = JSON.stringify(JSON.parse(props.raw), null, 2);
    } catch {
        invalid.value = true;
    }
}
</script>
