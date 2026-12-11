<script setup lang="ts">
// Inline SVG icon. Renders a Font Awesome 7 Solid glyph from the generated
// ICON_PATHS map (see lib/icons.ts) as inline SVG markup, which the strict
// CSP permits (only inline <script>/<style> are blocked). Decorative by
// default (aria-hidden); pass `label` to make it announced.
import { computed } from "vue";
import { ICON_PATHS, ICON_VIEWBOX } from "@/lib/icons";

const { name, size = 16 } = defineProps<{
  name: string;
  size?: number;
  label?: string;
}>();

const body = computed(() => ICON_PATHS[name] ?? ICON_PATHS["meteor"]);
</script>

<template>
  <svg
    :width="size"
    :height="size"
    :viewBox="ICON_VIEWBOX"
    :role="label ? 'img' : undefined"
    :aria-label="label || undefined"
    :aria-hidden="label ? undefined : 'true'"
    v-html="body"
  />
</template>
