<script setup lang="ts">
import {ref,watch,nextTick,onBeforeUnmount} from 'vue'
import {get} from '@/utils/request'
import {hydrateProtectedFileImages} from '@/utils/security'
const props=defineProps<{knowledgeId:string;kbId:string}>()
const images=ref<any[]>([]),root=ref<HTMLElement>(),error=ref('')
let generation=0
watch(()=>props.knowledgeId,async id=>{
 const run=++generation;images.value=[];error.value=''
 try{
  const rows:any[]=[]
  for(let page=1;;page++){
   const result:any=await get(`/api/v1/chunks/${encodeURIComponent(id)}?chunk_type=image_ocr&page=${page}&page_size=100`)
   if(run!==generation)return
   const batch=Array.isArray(result.data)?result.data:[];rows.push(...batch)
   if(batch.length<100)break
  }
  const seen=new Set<string>()
  for(const row of rows){
   let infos:any[]=[];try{infos=JSON.parse(row.image_info||'[]')}catch{continue}
   for(const info of infos){const url=info.url||info.original_url
    if(!url||seen.has(url)||!Array.isArray(info.ocr_regions))continue
    seen.add(url);images.value.push({...info,url,ratio:1})
   }
  }
  await nextTick();if(run===generation)await hydrateProtectedFileImages(root.value,{mode:'knowledgeBase',kbId:props.kbId})
 }catch{if(run===generation)error.value='图片识别对照加载失败，请刷新重试。'}
},{immediate:true})
onBeforeUnmount(()=>generation++)
function box(r:any){const b=r.bbox;return {left:`${b[0]*100}%`,top:`${b[1]*100}%`,width:`${(b[2]-b[0])*100}%`,height:`${(b[3]-b[1])*100}%`}}
function text(image:any,ids?:string[]){return ids?.map(id=>image.ocr_regions.find((r:any)=>r.id===id)?.text||'?').join(' / ')||'未能确定'}
</script>
<template>
<section ref="root" v-if="images.length||error" class="image-ocr-review">
 <h4>内嵌图片与识别坐标对照</h4><p>左右按图内坐标对应；此处不是文档页坐标。图表候选关联仍需核对。</p><p v-if="error">{{error}}</p>
 <article v-for="(image,index) in images" :key="image.url">
 <h5>图片 {{index+1}} · {{image.ocr_regions.length}} 个识别框</h5>
 <div class="image-ocr-pair"><div><img :src="image.url" alt="文档内嵌原图" @load="image.ratio=($event.target as HTMLImageElement).naturalWidth/($event.target as HTMLImageElement).naturalHeight" /></div>
 <div class="image-ocr-canvas" :style="{aspectRatio:String(image.ratio)}"><span v-for="r in image.ocr_regions" :key="r.id" class="image-ocr-token" :style="box(r)" :title="`${r.text} · ${Math.round(r.score*100)}%`"><svg width="100%" height="100%" viewBox="0 0 100 100" preserveAspectRatio="none"><text x="0" y="50" dominant-baseline="central" font-size="80" textLength="100" lengthAdjust="spacingAndGlyphs">{{r.text}}</text></svg></span></div></div>
 <details v-if="image.chart_relations?.length"><summary>候选关联 · 待核对</summary><p v-for="row in image.chart_relations" :key="row.value_id">数值：{{text(image,[row.value_id])}}；年份候选：{{text(image,row.year_candidates)}}；类别候选：{{text(image,row.category_candidates)}}；指标候选：{{text(image,row.metric_candidates)}}。{{row.reason}}</p></details>
 </article>
</section>
</template>
<style scoped>
.image-ocr-review{margin:16px 0}.image-ocr-review p{font-size:12px;color:var(--td-text-color-secondary)}.image-ocr-pair{display:grid;grid-template-columns:1fr 1fr;gap:12px;align-items:start}.image-ocr-pair img{display:block;width:100%}.image-ocr-canvas{position:relative;background:#fff}.image-ocr-token svg{display:block}.image-ocr-token{line-height:0;position:absolute;border:1px solid #16865d;box-sizing:border-box;overflow:hidden;color:#111}.image-ocr-review article{padding:12px 0;border-bottom:1px solid var(--td-component-border)}
</style>
