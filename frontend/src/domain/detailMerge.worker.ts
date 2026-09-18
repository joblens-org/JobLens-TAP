import { type DetailOutput } from './detailEntities'
import { mergeInWorker } from './detailWorker'
import { DetailStreamError, type SectionPatch } from './detailStream'
import type { DetailWindow } from './detailMerge'

self.onmessage = async (event: MessageEvent<{ prior: Record<string, DetailOutput>; patches: SectionPatch[]; window: DetailWindow }>) => {
  try {
    const updates = await mergeInWorker(event.data, new AbortController().signal)
    self.postMessage({ updates })
  } catch (error) {
    self.postMessage({ error: { kind: error instanceof DetailStreamError ? error.kind : 'merge_error', message: error instanceof Error ? error.message : 'Merge failed' } })
  }
}
