<template>
 <main class="reviews">
  <h1>{{ zh ? '答案人工审核' : 'Answer review' }}</h1>
  <p>{{ zh ? '批准后答案和原引用将发布到原会话，用户刷新会话即可查看。输入被拦截时，须由审核人填写答案。' : 'Approval publishes to the original conversation, visible on refresh. Blocked inputs require a reviewer-written answer.' }}</p>
  <p v-if="!auth.hasRole('admin')" role="alert">{{ zh ? '仅空间管理员可审核' : 'Workspace administrators only' }}</p>
  <template v-else>
   <label>{{ zh ? '状态' : 'Status' }} <select v-model="status" @change="offset=0;reload()"><option value="pending">{{ zh ? '待审核' : 'Pending' }}</option><option value="approved">{{ zh ? '已发布' : 'Published' }}</option><option value="rejected">{{ zh ? '已拒绝' : 'Rejected' }}</option></select></label>
   <button :disabled="busy" @click="reload">{{ zh ? '刷新' : 'Refresh' }}</button>
   <p v-if="error" role="alert">{{ error }}</p>
   <p v-if="!rows.length">{{ zh ? '暂无记录' : 'No reviews' }}</p>
   <ul><li v-for="row in rows" :key="row.id"><button @click="open(row.id)">{{ row.created_at }} · {{ row.surface }} · {{ row.reason }}</button><p>{{ row.excerpt }}</p></li></ul>
   <button :disabled="busy||offset===0" @click="offset-=25;reload()">{{ zh ? '上一页' : 'Previous' }}</button>
   <button :disabled="busy||rows.length<25" @click="offset+=25;reload()">{{ zh ? '下一页' : 'Next' }}</button>
   <section v-if="detail">
    <h2>{{ zh ? '待审内容（可能含敏感信息）' : 'Held content (may contain sensitive information)' }}</h2>
    <pre>{{ detail.text }}</pre>
    <h3>{{ zh ? '原始证据' : 'Original evidence' }}</h3>
    <pre v-for="(reference,index) in detail.references" :key="index">{{ reference }}</pre>
    <p>{{ zh ? '原会话' : 'Conversation' }}: {{ detail.session_id }} · {{ detail.message_id }}</p>
    <template v-if="detail.status==='pending'">
     <label><input v-model="replace" type="checkbox">{{ zh ? '编辑后发布（输入审核必须填写）' : 'Publish edited answer (required for input reviews)' }}</label>
     <label v-if="replace">{{ zh ? '发布内容' : 'Answer to publish' }}<textarea v-model="answer" rows="8" /></label>
     <label>{{ zh ? '审核说明（必填）' : 'Decision note (required)' }}<textarea v-model="note" maxlength="2000" rows="3" /></label>
     <button :disabled="busy||!note.trim()||(detail.surface==='input'&&(!replace||!answer.trim()))||(replace&&!answer.trim())" @click="decide('approve')">{{ zh ? '批准并发布' : 'Approve and publish' }}</button>
     <button :disabled="busy||!note.trim()" @click="decide('reject')">{{ zh ? '拒绝发布' : 'Reject' }}</button>
    </template>
    <p v-else>{{ detail.status }} · {{ detail.reviewer_id }} · {{ detail.decision_note }}</p>
   </section>
  </template>
 </main>
</template>
<script setup lang="ts">
import { computed,ref,watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAuthStore } from '@/stores/auth'
import { get,post } from '@/utils/request'
interface Review { id:string;session_id:string;message_id:string;surface:string;reason:string;status:string;excerpt:string;created_at:string;reviewer_id:string;decision_note:string }
interface Detail extends Review { text:string;references:unknown[]|null }
const auth=useAuthStore()
const {locale}=useI18n()
const zh=computed(()=>locale.value.startsWith('zh'))
const rows=ref<Review[]>([]),detail=ref<Detail|null>(null),status=ref('pending'),offset=ref(0),busy=ref(false),error=ref(''),note=ref(''),answer=ref(''),replace=ref(false)
let generation=0
const base=computed(()=>`/api/v1/tenants/${auth.effectiveTenantId}/rag-reviews`)
async function reload(){
 const g=++generation;rows.value=[];detail.value=null;busy.value=true;error.value=''
 try { const r=await get(base.value, {params:{status:status.value,limit:25,offset:offset.value}});if(g===generation)rows.value=r.data||[] }
 catch {if(g===generation)error.value=zh.value?'无法加载审核记录':'Could not load reviews'}
 finally{if(g===generation)busy.value=false}
}
async function open(id:string){
 const g=++generation;detail.value=null;busy.value=true;error.value=''
 try {const r=await get(`${base.value}/${id}`);if(g===generation){detail.value=r.data;note.value='';answer.value='';replace.value=detail.value?.surface==='input'}}
 catch{if(g===generation)error.value=zh.value?'无法读取待审内容':'Could not open review'}
 finally{if(g===generation)busy.value=false}
}
async function decide(decision:string){
 if(!detail.value)return
 const g=++generation;const id=detail.value.id;busy.value=true;error.value=''
 try {await post(`${base.value}/${id}/decision`,{decision,note:note.value,...(replace.value?{replacement:answer.value}:{})});if(g===generation)await reload()}
 catch{if(g===generation)error.value=zh.value?'审核未完成。若答案已修改、仍在生成或他人已审核，请刷新记录。':'Review failed. Refresh if the answer changed, is still running, or was already reviewed.'}
 finally{if(g===generation)busy.value=false}
}
watch(()=>[auth.effectiveTenantId,auth.hasRole('admin')],()=>{generation++;rows.value=[];detail.value=null;offset.value=0;if(auth.hasRole('admin'))void reload()},{immediate:true})
</script>
<style scoped>
.reviews{padding:24px;max-width:1000px;margin:auto;overflow-wrap:anywhere}pre{white-space:pre-wrap;background:var(--td-bg-color-secondarycontainer);padding:12px}label{display:block;margin:12px 0}textarea{display:block;width:100%}button,select{padding:6px 12px;margin:4px}li{margin:12px 0}
</style>
