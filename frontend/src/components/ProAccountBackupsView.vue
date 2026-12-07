<script setup>
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import { Archive, Download, Eye, RefreshCw, X } from 'lucide-vue-next'
import { api, saveDownload } from '../api'
import { formatTime } from '../utils'
import Pagination from './Pagination.vue'
import MessageBar from './MessageBar.vue'
const props=defineProps({defaultPageSize:{type:Number,default:10}})
const rows=ref([]),total=ref(0),page=ref(1),size=ref(props.defaultPageSize),query=ref(''),busy=ref(false),details=ref(null),detailBusy=ref(''),plan=ref(null),cleaning=ref(false)
const message=reactive({text:'',type:'success'})
let sequence=0,disposed=false
function show(text,type='success'){message.text=text;message.type=type}
async function load(){const request=++sequence;busy.value=true;try{const data=await api(`/api/pro-account-backups?page=${page.value}&page_size=${size.value}&query=${encodeURIComponent(query.value.trim())}`,{cache:'no-store'});if(disposed||request!==sequence)return;rows.value=data.items;total.value=data.total}catch(e){if(!disposed&&request===sequence)show(e.message,'error')}finally{if(request===sequence)busy.value=false}}
function search(){page.value=1;load()}
function setPage(v){page.value=v;load()}
function setSize(v){size.value=v;page.value=1;load()}
async function open(row){detailBusy.value=row.id;try{const data=await api(`/api/pro-account-backups/${encodeURIComponent(row.id)}/details`,{method:'POST'});if(!disposed)details.value=data}catch(e){show(e.message,'error')}finally{detailBusy.value=''}}
function download(){if(!details.value)return;saveDownload(new Blob([JSON.stringify(details.value,null,2)],{type:'application/json'}),new Headers(),`pro-backup-${details.value.email}.json`)}
async function preview(){cleaning.value=true;try{plan.value=await api('/api/pro-account-backups/cleanup-preview',{cache:'no-store'})}catch(e){show(e.message,'error')}finally{cleaning.value=false}}
const retained=computed(()=>Object.values(plan.value?.retained||{}).reduce((a,b)=>a+Number(b),0))
async function clean(){if(!plan.value||cleaning.value)return;cleaning.value=true;try{const result=await api('/api/pro-account-backups/cleanup',{method:'POST',body:{version:plan.value.version,request_id:crypto.randomUUID()}});plan.value=null;page.value=1;show(`已备份 ${result.backups} 个账号，删除 ${result.accounts_deleted} 个本地账号、${result.cards_deleted} 张已销卡。`);await load()}catch(e){show(e.message,'error');plan.value=null}finally{cleaning.value=false}}
onMounted(load)
onBeforeUnmount(()=>{disposed=true;sequence++;details.value=null})
</script>
<template>
 <div class="backup-page">
  <header class="backup-heading"><div><h1><Archive :size="24"/>Pro账号备份</h1><p>查看、导出已备份账号的完整资料。</p></div><button class="btn" :disabled="cleaning" @click="preview">{{cleaning?'正在核验…':'备份并清理历史'}}</button></header>
  <MessageBar :message="message"/>
  <section class="backup-panel">
   <form class="backup-toolbar" @submit.prevent="search"><input v-model="query" aria-label="搜索备份邮箱" placeholder="搜索邮箱"/><button class="btn" :disabled="busy" type="submit">搜索</button><button class="btn ghost" :disabled="busy" type="button" @click="load"><RefreshCw :size="15"/>刷新</button><span>共 {{total}} 条备份</span></form>
   <div class="backup-table"><table><thead><tr><th>邮箱</th><th>备份时间</th><th>凭据信息</th><th>本地账号</th><th>来源</th><th>操作</th></tr></thead><tbody><tr v-for="row in rows" :key="row.id"><td><strong>{{row.email}}</strong></td><td>{{formatTime(row.backed_at)}}</td><td>{{row.credentials_available?'已备份':'原资料已删除'}}</td><td>{{row.deleted_at?'已删除':'已备份，账号保留'}}<small v-if="row.deleted_at">{{formatTime(row.deleted_at)}}</small></td><td>{{row.reason}}</td><td><button class="btn ghost compact" :disabled="!!detailBusy" @click="open(row)"><Eye :size="14"/>{{detailBusy===row.id?'读取中…':'查看 / 导出'}}</button></td></tr><tr v-if="!rows.length"><td colspan="6" class="empty">{{busy?'正在读取备份…':'暂无备份记录'}}</td></tr></tbody></table></div>
   <Pagination :page="page" :page-size="size" :total="total" @update:page="setPage" @update:page-size="setSize"/>
  </section>
  <Teleport to="body"><div v-if="details" class="modal-backdrop" @click.self="details=null"><section class="modal-panel backup-dialog" role="dialog" aria-modal="true" aria-label="账号备份资料"><header><div><h2>{{details.email}}</h2><p>完整资料包含账号密码和令牌，请妥善保管导出文件。</p></div><button class="icon-button" aria-label="关闭备份资料" @click="details=null"><X :size="18"/></button></header><p v-if="details.note">{{details.note}}</p><details open><summary>账号凭据</summary><pre>{{JSON.stringify(details.credentials||{},null,2)}}</pre></details><details><summary>账号完整信息</summary><pre>{{JSON.stringify(details.profile,null,2)}}</pre></details><details><summary>订单、流程及历史记录</summary><pre>{{JSON.stringify(details.records,null,2)}}</pre></details><button class="btn primary" @click="download"><Download :size="15"/>导出完整备份</button></section></div>
  <div v-if="plan" class="modal-backdrop" @click.self="!cleaning&&(plan=null)"><section class="modal-panel backup-dialog" role="dialog" aria-modal="true" aria-label="确认历史清理"><header><h2>备份并清理历史</h2><button class="icon-button" :disabled="cleaning" aria-label="关闭清理确认" @click="plan=null"><X :size="18"/></button></header><p>先完整备份，再删除本地账号与已销卡记录。财务流水、余额总览和成本历史保留。</p><dl class="cleanup-counts"><div><dt>账号备份</dt><dd>{{plan.backup_emails.length}}</dd></div><div><dt>删除本地账号</dt><dd>{{plan.delete_emails.length}}</dd></div><div><dt>删除已销卡</dt><dd>{{plan.closed_card_ids.length}}</dd></div><div><dt>按规则保留账号</dt><dd>{{retained}}</dd></div></dl><p>保留未空间合并、流程中、API 商户未回款的账号；正在操作的记录暂不清理。</p><details><summary>查看将删除的账号</summary><pre>{{plan.delete_emails.join('\n')||'无'}}</pre></details><details v-if="Object.keys(plan.blocked||{}).length"><summary>暂不能清理的记录</summary><pre>{{JSON.stringify(plan.blocked,null,2)}}</pre></details><div class="modal-actions"><button class="btn" :disabled="cleaning" @click="plan=null">取消</button><button class="btn danger" :disabled="cleaning" @click="clean">{{cleaning?'正在备份并删除…':'确认备份并删除'}}</button></div></section></div></Teleport>
 </div>
</template>
<style scoped>
.backup-page{display:grid;gap:20px}.backup-heading,.backup-dialog header{display:flex;justify-content:space-between;gap:18px;align-items:center}.backup-heading h1{display:flex;align-items:center;gap:10px;margin:0;font-size:25px}.backup-heading p,.backup-dialog p{color:var(--muted);font-size:13px;line-height:1.7}.backup-panel{border:1px solid var(--line);border-radius:12px;background:var(--surface);padding:20px}.backup-toolbar{display:flex;align-items:center;gap:10px;margin-bottom:18px}.backup-toolbar input{max-width:340px;width:100%;padding:10px;border:1px solid var(--line);border-radius:7px;background:var(--bg);color:var(--text)}.backup-toolbar span,small{font-size:12px;color:var(--muted)}small{display:block;margin-top:5px}.backup-table{overflow:auto}table{width:100%;border-collapse:collapse;font-size:13px;text-align:left}th,td{padding:13px 12px;border-bottom:1px solid var(--line);white-space:nowrap}th{font-weight:500;color:var(--muted);background:var(--bg)}.empty{text-align:center;padding:36px;color:var(--muted)}.btn{display:inline-flex;gap:6px;align-items:center}.backup-dialog{width:min(900px,94vw);max-height:88vh;overflow:auto;padding:24px}.backup-dialog h2{margin:0;font-size:20px;overflow-wrap:anywhere}.backup-dialog pre{background:var(--bg);padding:14px;font-size:12px;white-space:pre-wrap;overflow-wrap:anywhere;max-height:350px;overflow:auto}.backup-dialog details{margin:16px 0}.cleanup-counts{display:grid;grid-template-columns:repeat(4,1fr);gap:12px}.cleanup-counts div{padding:14px;border:1px solid var(--line);border-radius:8px}.cleanup-counts dt{font-size:12px;color:var(--muted)}.cleanup-counts dd{font-size:24px;margin:10px 0 0}@media(max-width:700px){.backup-heading{align-items:flex-start;flex-direction:column}.backup-toolbar{flex-wrap:wrap}.cleanup-counts{grid-template-columns:repeat(2,1fr)}.backup-panel{padding:12px}}
</style>
