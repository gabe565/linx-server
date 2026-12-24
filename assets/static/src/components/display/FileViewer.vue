<template>
  <CardContent class="flex flex-col justify-center">
    <div
      v-if="state.mode === Modes.IMAGE"
      class="mx-auto"
      :class="{ 'w-full h-full flex flex-col': state.meta.mimetype === 'image/svg+xml' }"
    >
      <img :src="state.meta.direct_url" alt="" class="max-w-full h-auto rounded-md" />
    </div>

    <div v-else-if="state.mode === Modes.AUDIO">
      <audio controls preload="metadata" class="w-full rounded-md" @error="onMediaError">
        <source :src="state.meta.direct_url" :type="state.meta.mimetype" />
        Your browser doesn’t support playing {{ state.meta.mimetype }}.
      </audio>
    </div>

    <div v-else-if="state.mode === Modes.VIDEO">
      <video controls preload="metadata" class="w-full rounded-md" @error="onMediaError">
        <source :src="state.meta.direct_url" :type="state.meta.mimetype" />
        Your browser doesn’t support playing {{ state.meta.mimetype }}.
      </video>
    </div>

    <div v-else-if="state.mode === Modes.PDF">
      <object
        class="w-full h-[800px] rounded-md"
        :data="state.meta.direct_url"
        :type="state.meta.mimetype"
      >
        Your web browser does not support displaying PDF files.
      </object>
    </div>

    <MarkdownViewer
      v-else-if="!!state.content && state.mode === Modes.MARKDOWN"
      class="max-w-none"
      :content="state.content"
    />

    <div v-else-if="state.mode === Modes.ARCHIVE">
      <pre v-if="state.meta.archive_files" class="overflow-x-scroll max-h-[600px]">{{
        state.meta.archive_files.join("\n")
      }}</pre>
      <p v-if="state.meta.archive_truncated" class="pt-4 text-sm text-muted-foreground">
        {{
          state.meta.archive_files
            ? "This archive is too large to list completely. Some files are not shown."
            : "This archive is too large to list."
        }}
      </p>
    </div>

    <CSVViewer
      v-else-if="!!state.content && state.mode === Modes.CSV"
      class="space-y-4"
      :content="state.content"
    />

    <HighlightJS
      v-else-if="!!state.content && state.mode === Modes.TEXT"
      class="p-4"
      :class="[wrap ? 'whitespace-pre-wrap wrap-break-word' : 'overflow-x-scroll']"
      :language="state.meta.language"
      :code="state.content"
    />
  </CardContent>
</template>

<script setup lang="ts">
import { type PropType, defineAsyncComponent } from "vue";
import HighlightJS from "@/components/HighlightJS.ts";
import Modes from "@/components/display/fileModes.js";
import { CardContent } from "@/components/ui/card/index.js";

const MarkdownViewer = defineAsyncComponent(() => import("@/components/MarkdownViewer.vue"));

const CSVViewer = defineAsyncComponent(() => import("@/components/CSVViewer.vue"));

const props = defineProps({
  state: { type: Object, required: true },
  wrap: { type: Boolean, default: false },
  refreshUrl: { type: Function as PropType<() => Promise<string>>, required: true },
});

const MinRefreshInterval = 5000;
let lastRefresh = Date.now();

// Signed URLs expire, so seeking later needs a new one.
const onMediaError = async (e: Event) => {
  const el = e.target as HTMLMediaElement;
  const isSigned = new URL(props.state.meta.direct_url, location.href).origin !== location.origin;
  if (!isSigned || Date.now() - lastRefresh < MinRefreshInterval) return;
  lastRefresh = Date.now();

  const { currentTime, paused } = el;
  try {
    el.src = await props.refreshUrl();
    el.currentTime = currentTime;
    if (!paused) await el.play();
  } catch (err) {
    console.error(err);
  }
};
</script>
