import { createApp, h, ref } from 'vue'
import ElementPlus from 'element-plus'
import 'element-plus/dist/index.css'
import ShareDialog from '../../src/views/joblens/detail/components/ShareDialog.vue'

createApp({
  setup() {
    const open = ref(false)
    return () => h('main', [
      h('button', { onClick: () => { open.value = true } }, 'Open share'),
      h(ShareDialog, {
        modelValue: open.value,
        'onUpdate:modelValue': (value: boolean) => { open.value = value },
        clusterName: 'cluster-a',
        jobId: '123.0',
      }),
    ])
  },
}).use(ElementPlus).mount('#app')
