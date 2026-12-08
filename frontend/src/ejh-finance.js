import { summarizeUsageCosts } from './ejh-usage-cost.js'
import { createAccountEarnings } from './ejh-account-profit.js'
import { ejhDeadLoss } from './dead-account-loss.js'
import { applyPaymentPolicies, paymentOnlySummary, paymentMoney } from './payment-only.js'
import { summarizeReversalFees } from './ejh-reversal-fees.js'
import { financeProfit, usdToR } from './ejh-profit.js'
import { summarizeCardBalancesUSD } from './ejh-card-funding.js'
import { summarizeInFlightPayments } from './ejh-account-amounts.js'
import { authorizationDiscrepancies } from './ejh-reconciliation.js'
import { summarizeClearingCosts, tradeUnits, tradeMoney } from './ejh-clearing.js'
import { refundFeeSummary, refundFeeEntries } from './ejh-refund-fees.js'
import { applyRefundFeeOverrides, summarizeRefundFees } from './ejh-refund-cost.js'
import { summarizeConsumption } from './ejh-consumption.js'
import { pendingRefundSettlement } from './ejh-refund-settlement.js'

// Decimal cents for all USD/USDT arithmetic; R remains the downstream counter.
export function cents(value) {
  if (!/^-?\d{1,15}(\.\d{1,6})?$/.test(String(value ?? ''))) return null
  const negative=String(value).startsWith('-'),[whole,fraction='']=String(value).replace('-','').split('.')
  return (BigInt(whole)*100n+(BigInt(fraction.padEnd(6,'0'))+5000n)/10000n)*(negative?-1n:1n)
}
export function money(value) {
  if(value===null||value===undefined)return null
  const n=value<0n?-value:value
  return `${value<0n?'-':''}${n/100n}.${String(n%100n).padStart(2,'0')}`
}
const feeCents = value => {const n=cents(value);return n===null?null:(n+50n)/100n}
export function financeTime(value) {
  if(!value)return null
  const text=String(value),n=Date.parse(/^\d{4}-\d\d-\d\d[ T]\d\d:\d\d:\d\d(?:\.\d+)?$/.test(text)?text.replace(' ','T')+'+08:00':text)
  return Number.isFinite(n)&&n>0?n:null
}
export function beijingDay(value=Date.now()) {
  const n=typeof value==='number'?value:financeTime(value)
  return n===null?'':new Date(n+8*3600000).toISOString().slice(0,10)
}
export function consumptionSummary(cases=[],history=[]) {
  return summarizeConsumption(cases,history)
}
export function openingEntries(data) {
  const unique=new Map(),ops=data.operations||[]
  for(const card of data.cards||[]){
    if(card.issuer_linked===false||!card.remote?.orderNo)continue
    const op=ops.filter(o=>o.method==='open'&&['completed','resolved','import_pending'].includes(o.status)&&(o.order_no===card.remote.orderNo||o.card_id===card.id||o.result?.orderNo===card.remote.orderNo)).sort((a,b)=>(financeTime(a.created_at)||Infinity)-(financeTime(b.created_at)||Infinity))[0]
    const at=financeTime(op?.created_at||card.remote?.startTime)
    unique.set(card.remote.orderNo,{id:'open:'+card.remote.orderNo,kind:'opening',at,card:card.local?.name||card.remote.cardNo||card.remote.orderNo,reference:card.remote.orderNo,amount:'0.50',currency:'USDT',usd:null,note:at?'每张 0.50 USDT':'历史导入卡，开卡日期未记录'})
  }
  for(const op of ops){
    const order=op.order_no||op.result?.orderNo
    if(op.method!=='open'||!['completed','resolved','import_pending'].includes(op.status)||!order||unique.has(order))continue
    unique.set(order,{id:'open:'+order,kind:'opening',at:financeTime(op.created_at),card:order,reference:order,amount:'0.50',currency:'USDT',usd:null,note:'每张 0.50 USDT'})
  }
  return [...unique.values()]
}
export function financeOverview(data={}) {
  data=applyRefundFeeOverrides(applyPaymentPolicies(data))
  const paymentOnly=paymentOnlySummary(data,'ejh'),dead=ejhDeadLoss(data)
  const cards=data.cards||[],operations=data.operations||[],cases=data.cases||[]
  const reversal=summarizeReversalFees(data.trades||[],data.reversal_fee_percent??6,false,cards,operations)
  const usage=summarizeUsageCosts(cases,cards,operations,data.trades||[])
  const opening=openingEntries(data),consumption=consumptionSummary(cases,data.consumption_history||[])
  const gross=cents(data.recharge_ledger?.amount),deposit=feeCents(data.recharge_ledger?.amount),net=gross===null?null:gross-deposit
  const cardUSD=summarizeCardBalancesUSD(cards,operations),inFlight=summarizeInFlightPayments(cases,cards,operations,data.trades||[])
  const refundSettlement=pendingRefundSettlement(cards,data.trades||[])
  const clearing=summarizeClearingCosts(data.trades||[],cards,operations,cases)
  const externalTransfer=cents(data.recharge_ledger?.external_transfer_amount||'0')
  const rawClearingUSD=clearing.usd.amount
  const platformClearingUSD=externalTransfer===null||cents(rawClearingUSD)===null?null:money(cents(rawClearingUSD)-externalTransfer-BigInt(paymentOnly.costExcluded)-BigInt(dead.alreadyCost))
  const merchantFee=money((data.merchant_fees||[]).reduce((sum,row)=>sum+(cents(row.amount)||0n),0n))
  const registeredRefunds=refundFeeSummary(data.refund_fees||[])
  const automaticRefunds=summarizeRefundFees((data.trades||[]).filter(r=>!r.refund_fee_override),data.reversal_fee_percent??6,false,cards,operations)
  const refundFees={...registeredRefunds,amount:money((cents(registeredRefunds.amount)||0n)+(cents(automaticRefunds.usd.amount)||0n)),count:registeredRefunds.count+automaticRefunds.count,manualCount:registeredRefunds.count,automaticCount:automaticRefunds.count,missing:registeredRefunds.missing+automaticRefunds.missing+automaticRefunds.pending,estimated:registeredRefunds.estimated||automaticRefunds.estimated}
  const reasons=[];let account=0n
  const balances=data.balance?.data?.abroadList
  if(!Array.isArray(balances)||!balances.length)reasons.push('EJH 账户余额未查询')
  else {
    const seen=new Set()
    for(const item of balances){
      const n=cents(item.balance)
      if(n===null||seen.has(item.currency)){reasons.push('EJH 账户余额待核实');continue}
      seen.add(item.currency)
      if(item.currency==='USD')account+=n
      else if(n!==0n)reasons.push('EJH 非 USD 余额缺少折算依据')
    }
  }
  if(net===null)reasons.push('充值总账未填写')
  if(paymentOnly.missing)reasons.push('只付款支出金额待核实')
  if(externalTransfer===null)reasons.push('平台外转出金额待核实')
  if(cardUSD.missing)reasons.push(`${cardUSD.missing} 张卡余额或折算依据缺失`)
  if(inFlight.paymentUSD.missing)reasons.push(`${inFlight.paymentUSD.missing} 笔在途付款待核实`)
  if(refundSettlement.missing)reasons.push(`${refundSettlement.missing} 笔退款待销卡结算金额待核实`)
  const loss=reasons.length?null:net-externalTransfer-BigInt(paymentOnly.amount)-account-(cents(cardUSD.amount)||0n)-(cents(inFlight.paymentUSD.amount)||0n)-(cents(refundSettlement.amount)||0n)
  const openingFee=money(BigInt(opening.length)*50n)
  let earnings=financeProfit({openingUSD:openingFee,reversalUSD:reversal.usd.amount??(!reversal.count?'0.00':null),rechargeUSD:money(deposit),clearingUSD:platformClearingUSD,refundUSD:refundFees.amount,merchantUSD:merchantFee,deadUSD:money(BigInt(dead.amount)),usageUSD:usage.usd.amount,consumption:consumption.total,
    costMissing:usage.missing+dead.missing+paymentOnly.missing+reversal.missing+reversal.pending+reversal.usd.missing+clearing.missing+clearing.pending,refundMissing:refundFees.missing,consumptionMissing:consumption.missing,estimated:!!reversal.count||clearing.estimated||usage.estimated})
  const refundPrincipalUSD=money(cents(tradeMoney(clearing.entries.filter(e=>e.refund&&!e.refundPending&&!e.incomplete).reduce((sum,e)=>sum+(tradeUnits(String(e.usd).replace('-',''))||0n),0n))))
  earnings=cashflowSummary({earnings,clearingUSD:platformClearingUSD,refundPrincipalUSD}).earnings
  const reconciliation=authorizationDiscrepancies(cases,(data.trades||[]).filter(t=>!paymentOnly.rows.some(p=>p.card_id===t.card_id)),cards,operations,inFlight.authorizationKeys)
  // Cash reconciliation still accounts for disclosed refund fees; excluding
  // them from operating profit must not manufacture an unexplained cash gap.
  // Recharge fees are already deducted in net receipts, so do not deduct again.
  const rawGap=loss===null||earnings.costUSD===null||refundFees.missing?null:money(loss-(cents(earnings.costUSD)+(cents(refundFees.amount)||0n)-(cents(merchantFee)||0n)))
  const adjustment=cents(data.reconciliation_adjustments?.amount??'0.00')
  const gap=rawGap===null||adjustment===null?null:money(cents(rawGap)+adjustment)
  const closurePending='0.00' // Returned shortfalls are usage expenses, not expected refunds.
  const unexplained=gap===null||closurePending===null?null:money(cents(gap)-cents(closurePending))
  const assets=reasons.length?null:money(account+(cents(cardUSD.amount)||0n)+(cents(inFlight.paymentUSD.amount)||0n)+(cents(refundSettlement.amount)||0n))
  return {usage,refundSettlement,refundPrincipalUSD,dead,paymentOnly,reversal,earnings,merchantFee,openingCount:opening.length,openingFee,consumption,netR:usdToR(money(net)),lossR:usdToR(money(loss)),
    reconciliation,rawGap,adjustment:money(adjustment),gap,clearing,rawClearingUSD,platformClearingUSD,externalTransfer:money(externalTransfer),refundFees,closurePending,unexplained,assets,
    gross:money(gross),depositFee:money(deposit),net:money(net),loss:money(loss),lossReasons:[...new Set(reasons)],
    estimated:!!(cardUSD.estimated||inFlight.paymentUSD.estimated),stale:cards.filter(c=>c.remote?.status!=='2'&&c.balance_error).length,
    accountUSD:money(account),cardUSD,inFlight}
}
export function periodRange(mode,date=beijingDay()) {
  const at=financeTime(date+'T00:00:00+08:00')
  if(mode==='all')return {start:-Infinity,end:Infinity,label:'全部记录'}
  if(at===null)return {start:Infinity,end:-Infinity,label:'日期无效'}
  let start=at,end=at+86400000,label=date
  if(mode==='week'){
    const weekday=new Date(at+8*3600000).getUTCDay()||7
    start=at-(weekday-1)*86400000;end=start+7*86400000;label=beijingDay(start)+' — '+beijingDay(end-1)
  }else if(mode==='month'){
    start=financeTime(date.slice(0,7)+'-01T00:00:00+08:00')
    const d=new Date(start+8*3600000);d.setUTCMonth(d.getUTCMonth()+1)
    end=d.getTime()-8*3600000;label=date.slice(0,7)
  }
  return {start,end,label}
}
export function financeEvents(data,history={}) {
  data=applyRefundFeeOverrides(applyPaymentPolicies(data))
  const paymentOnly=paymentOnlySummary(data,'ejh'),dead=ejhDeadLoss(data)
  const events=openingEntries(data),seen=new Map(),cards=data.cards||[],operations=data.operations||[]
  const cardNames=new Map(cards.map(c=>[c.id,c.local?.name||c.remote?.cardNo||c.id]))
  for(const r of dead.rows){events.push({id:"dead:"+r.id,kind:"dead",at:financeTime(r.at),email:r.email,card:r.card_id,usd:r.amount==null?null:paymentMoney(r.amount),amount:r.amount==null?null:paymentMoney(r.amount),currency:"USD",incomplete:r.missing,estimated:r.estimated,note:"死号本金亏损，已扣实际回款"});if(r.alreadyCost)events.push({id:"dead-reclass:"+r.id,kind:"clearing",at:financeTime(r.at),usd:paymentMoney(-r.alreadyCost),amount:paymentMoney(-r.alreadyCost),currency:"USD",note:"已计清算转入死号亏损，避免重复成本"})}
 for(const fee of data.merchant_fees||[])events.push({id:'merchant:'+fee.request_id,kind:'merchant',at:financeTime(fee.at),email:fee.email,card:fee.card_id,reference:fee.request_id,amount:fee.amount,currency:'USD',usd:fee.amount,note:'API 商户最终成功 · 外部收费'})
  for(const fee of refundFeeEntries(data.refund_fees||[])) {
    const valid=/^\d{1,12}(\.\d{1,2})?$/.test(String(fee.amount??''))&&(cents(fee.amount)||0n)>0n
    events.push({id:'refund-fee:'+fee.id,kind:'refund',at:financeTime(fee.at),reference:fee.id,amount:valid?fee.amount:null,currency:'USD',usd:valid?fee.amount:null,incomplete:!valid,estimated:fee.source==='balance_reconciliation',note:(fee.source==='balance_reconciliation'?'余额核对登记':'手动登记')+' · '+fee.note})
  }
  for(const entry of summarizeUsageCosts(data.cases||[],cards,operations,data.trades||[]).entries)events.push({...entry,kind:'usage',card:cardNames.get(entry.card_id)||entry.card_id,note:entry.reason||'实际使用消耗 · 已回款后按付款减回款计算；已计清算不重复扣除，USD 按开卡比例估算'})
  const historyMonth=/^20\d{2}-(0[1-9]|1[0-2])$/.test(data.recharge_ledger?.history_month||'')?data.recharge_ledger.history_month:null
  for(const e of summarizeClearingCosts(data.trades||[],cards,operations,data.cases||[]).entries){
    const t=e.record.trade
    events.push({id:'clearing:'+e.record.card_id+':'+(t.tradeNo||e.record.id),kind:'clearing',at:financeTime(t.createdAt)||financeTime(t.tradeTime),card:cards.find(c=>c.id===e.record.card_id)?.local?.name||t.orderNo,reference:t.tradeNo,cardID:e.record.card_id,authorization:t.authCode,amount:e.amount,currency:e.currency,usd:e.usd,usd_precise:e.usd,refundPrincipal:!!e.refund&&!e.refundPending,incomplete:e.incomplete,note:e.refundPending?'已申请退款的清算本金 · 计入在途，不计成本':e.pending?'清算待入账，未计成本':e.refund?'清算退款冲减成本':e.estimated?'清算成本 · USD 估算':'清算成本 · 已入账'})
  }
  for(const record of (data.trades||[]).filter(r=>['5','16'].includes(r.trade?.tradeType)&&!r.refund_fee_override)){
    const fee=summarizeRefundFees([record],data.reversal_fee_percent??6,false,cards,operations),t=record.trade
    events.push({id:'refund-estimate:'+record.id,kind:'refund',at:financeTime(t.createdAt)||financeTime(t.tradeTime),card:cards.find(c=>c.id===record.card_id)?.local?.name||t.orderNo,reference:t.tradeNo,amount:fee.usd.amount,currency:'USD',usd:fee.usd.amount,incomplete:!!(fee.missing||fee.pending),estimated:true,note:fee.pending?'退款尚未入账，手续费待确认':`退款手续费 · 按 ${record.reversal_fee?.percent??data.reversal_fee_percent??6}% ${record.reversal_fee?'已回款锁定费率':'当前配置'}计算`})
  }
  for(const row of paymentOnly.rows){
    if(row.missing){events.push({id:'payment-only-missing:'+row.card_id,kind:'clearing',at:null,usd:null,incomplete:true,note:'只付款支出待核实'});continue}
    const net=row.entries.reduce((s,e)=>s+(cents(e.usd)||0n),0n)
    // Full source evidence can be reclassified on its original date. A partial
    // manual fallback stays explicitly undated instead of inventing dates.
    if(net===BigInt(row.costExcluded))for(const e of row.entries){
      const t=e.record.trade,n=cents(e.usd)
      if(n===null||e.incomplete)continue
      events.push({id:'payment-only:'+row.card_id+':'+(t.tradeNo||e.record.id),kind:'clearing',at:financeTime(t.createdAt)||financeTime(t.tradeTime),card:row.last4,reference:t.tradeNo,cardID:row.card_id,refundExclusion:!!e.refund,usd:money(-n),amount:money(-n),currency:'USD',note:'只付款本金单列，冲减业务清算成本'})
    }else if(row.costExcluded)events.push({id:'payment-only:'+row.card_id,kind:'clearing',at:null,card:row.last4,usd:paymentMoney(-row.costExcluded),amount:paymentMoney(-row.costExcluded),currency:'USD',paymentOnlyUndated:true,note:'只付款本金单列 · 历史日期待核实'})
  }
  events.push(...externalTransferCostEvents(data,history))
  for(const record of data.trades||[]){
    if(record.trade?.tradeType!=='2')continue
    const key=(record.card_id||record.trade.orderNo||'')+':'+(record.trade.tradeNo||record.id)
    const prev=seen.get(key)
    if(!prev||(financeTime(record.synced_at)||0)>=(financeTime(prev.synced_at)||0))seen.set(key,record)
  }
  for(const [key,record] of seen){
    const fee=summarizeReversalFees([record],data.reversal_fee_percent??6,false,cards,operations,true),t=record.trade
    // Attribute fees to issuer posting, as with refunds and clearing. Some
    // channels return an unzoned UTC tradeTime alongside a Beijing createdAt.
    events.push({id:'reversal:'+key,kind:'reversal',at:financeTime(t.createdAt)||financeTime(t.tradeTime),card:cards.find(c=>c.id===record.card_id)?.local?.name||t.orderNo,reference:t.tradeNo,
      email:(data.cases||[]).find(c=>c.id===record.payment_order_id)?.email||'',amount:fee.rows[0]?.amount??null,currency:fee.rows[0]?.currency||t.cardCurrency||'',usd:money(cents(fee.usd.amount)),usd_precise:fee.usd.amount,
      incomplete:!!(fee.missing||fee.pending||fee.usd.missing),note:fee.pending?'待确认，未计入':`按 ${fee.percent}% 估算${record.reversal_fee?'（已回款锁定）':'（当前设置）'}`})
  }
  for(const event of history.recharges||data.recharge_history||[]){
    const after=feeCents(event.after||'0'),before=feeCents(event.before||'0')
    events.push({id:event.id,kind:'recharge',at:event.baseline?null:financeTime(event.at),month:event.baseline&&(!data.recharge_ledger?.history_month_recorded_at||financeTime(event.at)<=financeTime(data.recharge_ledger.history_month_recorded_at))?historyMonth:null,reference:event.id,amount:money(after-before),currency:'USD',usd:money(after-before),note:event.baseline?(historyMonth?'历史充值归属 '+historyMonth+'，具体日期未记录':'历史充值基数，未分摊日期'):'充值总账变动 '+event.delta+' USD'})
  }
  const usageDays=[...new Map((history.usage_days||[]).map(row=>[row.id,row])).values()]
  for(const row of usageDays)if(row.amount!==0)events.push({id:row.id,day:row.day,kind:'consumption',at:financeTime(row.day+'T12:00:00+08:00'),email:row.email,reference:row.id,amount:row.amount,currency:'R',note:row.source==='sub2_daily'?'Sub2 实际用户扣费 · 北京时间':'旧采集增量 · 等待按实际消费日期核对'})
  const deposit=feeCents(data.recharge_ledger?.amount)
  const recordedDeposit=events.filter(e=>e.kind==='recharge').reduce((n,e)=>n+(cents(e.usd)||0n),0n)
  if(deposit!==null&&deposit!==recordedDeposit)events.push({id:'legacy-recharge',kind:'recharge',at:null,month:historyMonth,amount:money(deposit-recordedDeposit),usd:money(deposit-recordedDeposit),currency:'USD',note:historyMonth?'历史充值归属 '+historyMonth+'，具体日期未记录':'未记录日期的历史充值手续费'})
  const consumption=consumptionSummary(data.cases||[],history.consumption||data.consumption_history||[])
  const recordedR=usageDays.reduce((n,r)=>n+(Number.isFinite(r.amount)?r.amount:0),0)
  if(consumption.total!==null&&consumption.total>recordedR+0.0000001)events.push({id:'legacy-consumption',kind:'consumption',at:null,amount:consumption.total-recordedR,currency:'R',note:'首次采集的历史累计消费，无法还原每天发生额'})
  return attributeRefundCosts(events).sort((a,b)=>(b.at??-Infinity)-(a.at??-Infinity)||String(a.id).localeCompare(String(b.id)))
}
// A transfer to the payment-only bucket is a reclassification, not a new
// expense. Reverse the old exclusion on its original accounting date (oldest
// recorded funding first). Undated historical exclusions remain undated.
// Ordinary edits of the external total keep their existing dated semantics.
function externalTransferCostEvents(data,history) {
  const records=[...new Map((history.external_transfers||data.external_transfer_history||[]).map(e=>[e.id,e])).values()]
    .sort((a,b)=>(financeTime(a.at)??Infinity)-(financeTime(b.at)??Infinity)||String(a.id).localeCompare(String(b.id)))
  const events=[],sources=[],policies=new Set((data.payment_policies||[]).map(p=>p.card_id))
  let recorded=0n,head=0
  for(const event of records){
    const delta=cents(event.delta),recordedAt=financeTime(event.at),at=event.baseline?null:recordedAt
    const base={id:'external:'+event.id,kind:'clearing',externalTransfer:true,recordedAt,at,reference:event.id,currency:'USD'}
    if(delta===null){events.push({...base,amount:null,usd:null,incomplete:true,note:'平台外转出调整金额待核实'});continue}
    recorded+=delta
    if(delta===0n)continue
    const legacy=/^重新分类为只付款支出：(ejh-[a-f0-9]{32})$/.exec(event.note||'')
    const cardID=event.kind==='payment_only_reclassification'?event.card_id:legacy&&policies.has(legacy[1])?legacy[1]:null
    const reclassified=delta<0n&&!!cardID
    if(delta>0n)sources.push({remaining:delta,at,recordedAt,id:event.id})
    if(reclassified){
      let remaining=-delta,index=0
      while(remaining>0n&&head<sources.length){
        const source=sources[head],amount=remaining<source.remaining?remaining:source.remaining
        if(amount>0n)events.push({...base,id:base.id+':source:'+index++,at:source.at,recordedAt:source.recordedAt,reclassifiedAt:recordedAt,
          paymentOnlyReclassification:true,cardID,sourceReference:source.id,amount:money(amount),usd:money(amount),
          note:'只付款分类转移 · 冲回原平台外转出记录（'+(source.at===null?'历史消费日期未记录':beijingDay(source.at))+'），不作为分类当天新成本'})
        source.remaining-=amount;remaining-=amount
        if(source.remaining===0n)head++
      }
      if(remaining>0n)events.push({...base,id:base.id+':unallocated',at:null,recordedAt:null,reclassifiedAt:recordedAt,
        paymentOnlyReclassification:true,cardID,amount:money(remaining),usd:money(remaining),
        note:'只付款分类转移 · 原外转出日期未记录，不作为分类当天新成本'})
      continue
    }
    if(delta<0n){
      let remaining=-delta
      while(remaining>0n&&head<sources.length){const source=sources[head],amount=remaining<source.remaining?remaining:source.remaining;source.remaining-=amount;remaining-=amount;if(source.remaining===0n)head++}
    }
    events.push({...base,amount:money(-delta),usd:money(-delta),note:'平台外转出 · '+(event.baseline?'累计历史扣减，消费日期未记录':'按登记时间调整清算成本')+(event.note?' · '+event.note:'')})
  }
  const transfer=cents(data.recharge_ledger?.external_transfer_amount||'0')
  if(transfer!==null&&transfer!==recorded)events.push({id:'external-transfer-baseline',kind:'clearing',externalTransfer:true,recordedAt:financeTime(data.recharge_ledger?.external_transfer_updated_at),at:null,
    amount:money(recorded-transfer),usd:money(recorded-transfer),currency:'USD',note:'平台外转出 · 未记录日期的累计扣减'+(data.recharge_ledger?.external_transfer_note?' · '+data.recharge_ledger.external_transfer_note:'')})
  return events
}
// Refund cash is reported on its receipt date. Its cost reduction belongs to
// the original clearing, never to the day principal happens to return.
function attributeRefundCosts(events) {
  const groups=new Map(),allocations=new Map(),out=[]
  const key=e=>JSON.stringify([e.cardID,e.authorization,e.currency])
  for(const e of events)if(e.id.startsWith('clearing:')&&!e.refundPrincipal&&!e.incomplete&&e.authorization){
    const amount=tradeUnits(e.usd_precise??e.usd)
    if(amount>0n){const rows=groups.get(key(e))||[];rows.push({event:e,left:amount});groups.set(key(e),rows)}
  }
  for(const rows of groups.values())rows.sort((a,b)=>(a.event.at??Infinity)-(b.event.at??Infinity)||a.event.id.localeCompare(b.event.id))
  const refunds=events.filter(e=>e.refundPrincipal).sort((a,b)=>(a.at??Infinity)-(b.at??Infinity)||a.id.localeCompare(b.id))
  for(const e of refunds){
    out.push({...e,cashOnly:true})
    let remaining=tradeUnits(String(e.usd_precise??e.usd).replace('-',''))
    const parts=[]
    if(remaining!==null&&!e.incomplete)for(const original of groups.get(key(e))||[]){
      if(remaining===0n)break
      // A later unrelated clearing cannot justify an earlier refund.
      if(e.at!==null&&original.event.at!==null&&original.event.at>e.at)continue
      const amount=remaining<original.left?remaining:original.left
      if(amount<=0n)continue
      original.left-=amount;remaining-=amount
      parts.push({at:original.event.at,amount,reference:original.event.reference,unallocated:original.event.at===null})
    }
    if(remaining===null||remaining>0n||e.incomplete)parts.push({at:null,amount:remaining,unallocated:true})
    allocations.set(JSON.stringify([e.cardID,e.reference]),parts)
    parts.forEach((part,i)=>out.push({...e,id:e.id+':cost:'+i,at:part.at,postedAt:e.at,refundPrincipal:false,refundCostAdjustment:true,
      refundUnallocated:!!part.unallocated,amount:part.amount===null?null:tradeMoney(-part.amount),usd:part.amount===null?null:tradeMoney(-part.amount),usd_precise:part.amount===null?null:tradeMoney(-part.amount),currency:'USD',
      note:part.unallocated?'退款对应原支出日期或金额待核对，未算作到账日利润':'退款抵减原清算成本 · 原流水 '+part.reference+'；退款入账 '+beijingDay(e.at)}))
  }
  for(const e of events){
    if(e.refundPrincipal)continue
    if(!e.refundExclusion){out.push(e);continue}
    const parts=allocations.get(JSON.stringify([e.cardID,e.reference]))
    const total=tradeUnits(e.usd)
    if(!parts?.length||total===null){out.push({...e,at:null,refundUnallocated:true});continue}
    const basis=parts.reduce((n,p)=>n+(p.amount||0n),0n)
    let left=total
    parts.forEach((part,i)=>{
      const amount=i===parts.length-1?left:basis?total*(part.amount||0n)/basis:0n;left-=amount
      out.push({...e,id:e.id+':cost:'+i,at:part.at,refundUnallocated:!!part.unallocated,amount:tradeMoney(amount),usd:tradeMoney(amount),usd_precise:tradeMoney(amount)})
    })
  }
  return out
}
export function eventAmountR(event) {
  if(event.incomplete)return null
  if(event.kind==='consumption')return financeProfit({openingUSD:0,reversalUSD:0,rechargeUSD:0,consumption:event.amount}).consumptionR
  return usdToR(event.kind==='opening'?event.amount:event.usd)
}
function summarizeEvents(events) {
  let usd=0n,usdt=0n,reversalUSD=0n,rechargeUSD=0n,rechargeMissing=0,clearingUSD=0n,externalTransferUSD=0n,refundUSD=0n,refundMissing=0,merchantUSD=0n,deadUSD=0n,usageUSD=0n,refundPrincipalUSD=0n,refundPrincipalMissing=0,r=0,missing=0,consumptionMissing=0,opening=0
  const original=new Map()
  for(const e of events){
    if(e.kind==='consumption'){
      if(e.amount===null||e.amount===undefined||e.amount===''||!Number.isFinite(Number(e.amount))||Number(e.amount)<0)consumptionMissing++
      else r+=Number(e.amount)
      continue
    }
    if(e.cashOnly){
      const value=tradeUnits(String(e.usd_precise??e.usd).replace('-',''));if(value!==null&&!e.incomplete)refundPrincipalUSD+=value;else refundPrincipalMissing++
      continue
    }
    if(e.kind==='opening'){usdt+=cents(e.amount)||0n;opening++;continue}
    if(e.kind==='reversal'&&e.amount!==null){const n=cents(e.amount);if(n!==null)original.set(e.currency,(original.get(e.currency)||0n)+n)}
    const raw=e.usd_precise??e.usd
    const n=cents(raw)===null?null:BigInt(String(raw).replace('-','').split('.')[0])*1000000n+BigInt((String(raw).split('.')[1]||'').padEnd(6,'0'))
    if(e.kind==='recharge'){
      if(n===null||e.incomplete)rechargeMissing++
      else rechargeUSD+=String(raw).startsWith('-')?-n:n
      continue
    }
    if(e.kind==='refund'){
      if(n===null||e.incomplete)refundMissing++
      else refundUSD+=String(raw).startsWith('-')?-n:n
      continue
    }
    if(n===null||e.incomplete){missing++;continue}
    const signed=String(raw).startsWith('-')?-n:n
    usd+=signed
    if(e.kind==='reversal')reversalUSD+=signed
    if(e.kind==='clearing')clearingUSD+=signed
    if(e.externalTransfer)externalTransferUSD-=signed
    if(e.kind==='merchant')merchantUSD+=signed
 if(e.kind==='dead')deadUSD+=signed
    if(e.kind==='usage')usageUSD+=signed
  }
  const rounded=n=>money(((n<0n?-n:n)+5000n)/10000n*(n<0n?-1n:1n))
  const earnings=financeProfit({openingUSD:money(usdt),reversalUSD:rounded(reversalUSD),rechargeUSD:rounded(rechargeUSD),clearingUSD:rounded(clearingUSD),refundUSD:rounded(refundUSD),merchantUSD:rounded(merchantUSD),deadUSD:rounded(deadUSD),usageUSD:rounded(usageUSD),consumption:r,costMissing:missing,consumptionMissing,refundMissing,rechargeMissing,estimated:events.some(e=>!['refund','recharge'].includes(e.kind)&&(e.kind==='reversal'||e.estimated))})
  return {refundPrincipalUSD:refundPrincipalMissing?null:rounded(refundPrincipalUSD),usd:rounded(usd),usdt:money(usdt),reversalUSD:rounded(reversalUSD),rechargeUSD:rechargeMissing?null:rounded(rechargeUSD),clearingUSD:rounded(clearingUSD),externalTransferUSD:rounded(externalTransferUSD),refundUSD:refundMissing?null:rounded(refundUSD),merchantUSD:rounded(merchantUSD),deadUSD:rounded(deadUSD),usageUSD:rounded(usageUSD),r,missing:missing+consumptionMissing+refundMissing+rechargeMissing,opening,earnings,original:[...original].map(([currency,n])=>({currency,amount:money(n)}))}
}
export function prepareFinanceReport(data,history={}) {
  const accountData=applyRefundFeeOverrides(applyPaymentPolicies(data))
  const earnings=createAccountEarnings(accountData),normalized=new Map((data.cases||[]).map((row,i)=>[row,accountData.cases[i]]))
  return {all:financeEvents(data,history),overview:financeOverview({...data,consumption_history:history.consumption||data.consumption_history}),openedCases:data.cases,accountEarnings:row=>earnings(normalized.get(row))}
}

// Undated historical evidence only affects periods it could belong to. A
// disconnected old downstream must not block unrelated, fully reconciled days.
function consumptionOverlaps(row,range) {
  const start=financeTime(row.start_day+'T00:00:00+08:00'),end=financeTime(row.end_day+'T00:00:00+08:00')
  return start===null||end===null||end<start||start<range.end&&end+86400000>range.start
}
function cashflowSummary(row) {
  row.earnings={...row.earnings,refundPrincipalR:usdToR(row.refundPrincipalUSD)}
  return row
}
export function openedAccountRows(cases=[],range=periodRange('all'),earningsForRow=null) {
  const accounts=new Map()
  for(const row of cases){
    if(row.payment_status!=='success'||row.plan==='codex_point')continue
    const at=financeTime(row.opened_at)
    // Order creation/refund times cannot stand in for a missing opening time.
    if(at===null||at<range.start||at>=range.end)continue
    const key=String(row.email||'').trim().toLowerCase()
    if(!key)continue
    const previous=accounts.get(key)
    // The count and drill-down share one deduplicated set. Show the latest
    // successful opening within the selected period for repeat subscribers.
    if(previous&&financeTime(previous.opened_at)>=at)continue
    accounts.set(key,row)
  }
  return [...accounts].map(([email,row])=>{
    const account={email,opened_at:row.opened_at,plan:row.plan||'',state:row.state||'',deleted:!!row.deleted,last4:String(row.last4||'').slice(-4)}
    if(earningsForRow){
      const earnings=earningsForRow(row)
      // Allocate one fixed 0.50 USD (3.35 R) opening fee in this drill-down.
      // Keep cached account earnings and the report's existing fee totals intact.
      const {openingR,profitR}=financeProfit({openingUSD:'0.50',reversalUSD:0,rechargeUSD:0,consumption:earnings.profitR})
      account.earnings={...earnings,openingR,profitR}
    }
    return account
  }).sort((a,b)=>financeTime(b.opened_at)-financeTime(a.opened_at)||a.email.localeCompare(b.email))
}
export function openedAccountCount(cases=[],range=periodRange('all')) {
  return openedAccountRows(cases,range).length
}
export function financeReport(data,history={},mode='day',date=beijingDay(),prepared=null) {
  const range=periodRange(mode,date),{all,overview,openedCases,accountEarnings}=prepared||prepareFinanceReport(data,history)
  const events=all.filter(e=>mode==='all'||e.month&&mode==='month'&&e.month===date.slice(0,7)||e.at!==null&&e.at>=range.start&&e.at<range.end)
  const summary=summarizeEvents(events)
  if(mode!=='all'&&all.some(e=>e.paymentOnlyUndated)){summary.earnings.profitR=null;summary.earnings.incomplete=true}
  if(mode==='all'){
    summary.refundPrincipalUSD=overview.refundPrincipalUSD
    summary.r=overview.consumption.total
    summary.rechargeUSD=overview.depositFee
    summary.externalTransferUSD=overview.externalTransfer
    summary.clearingUSD=overview.platformClearingUSD
    summary.usageUSD=overview.usage.usd.amount
    summary.usd=money((cents(summary.reversalUSD)||0n)+(cents(summary.clearingUSD)||0n)+(cents(summary.merchantUSD)||0n)+(cents(summary.usageUSD)||0n)+BigInt(overview.dead.amount))
    summary.missing+=overview.consumption.missing
    summary.earnings=overview.earnings
  }
  const groups=new Map()
  for(const e of events){
    const key=financeEventPeriod(e,mode)
    if(!groups.has(key))groups.set(key,[])
    groups.get(key).push(e)
  }
  const rows=[...groups].map(([day,list])=>({day,...summarizeEvents(list)})).sort((a,b)=>b.day.localeCompare(a.day))
  // Unknown recharge fees affect disclosure only. Unknown consumption or
  // payment principal still prevents a complete operating profit.
  for(const row of [summary,...rows]){
    if(overview.depositFee===null){row.missing++;row.rechargeUSD=null;row.earnings={...row.earnings,rechargeR:null}}
    if(overview.consumption.missing||overview.paymentOnly.missing||mode!=='all'&&all.some(e=>e.paymentOnlyUndated))row.earnings={...row.earnings,profitR:null,incomplete:true}
  }
  const baseline=all.filter(e=>e.kind==='consumption'&&e.at===null).reduce((n,r)=>n+Number(r.amount),0)
  const usage=history.consumption||[],days=history.usage_days||[],dailyTotals=new Map(),usageIDs=new Set(usage.map(r=>r.id)),byEmail=new Map()
  for(const row of usage){const key=String(row.email||'').toLowerCase();byEmail.set(key,byEmail.has(key)?null:row.id)}
  for(const day of new Map(days.map(row=>[row.id,row])).values()){
    let id=String(day.id||'').replace(/:\d{4}-\d{2}-\d{2}$/,'')
    if(!usageIDs.has(id))id=byEmail.get(String(day.email||'').toLowerCase())||id
    dailyTotals.set(id,(dailyTotals.get(id)||0)+(Number.isFinite(day.amount)?day.amount:0))
  }
  const pending=row=>!row.daily_checked_at||!!row.daily_error||Number(row.total)>(dailyTotals.get(row.id)||0)+0.000001
  const affected=usage.filter(r=>consumptionOverlaps(r,range))
  const dailyPending=affected.filter(pending).length,dailyErrors=affected.filter(r=>r.daily_error).length
  const historicalPending=usage.filter(r=>!consumptionOverlaps(r,range)&&pending(r)).length
  const monthlyUndated=all.filter(e=>e.month&&(mode==='all'||Number.isFinite(range.start)&&Number.isFinite(range.end)&&e.month>=beijingDay(range.start).slice(0,7)&&e.month<=beijingDay(range.end-1).slice(0,7))).length
  const undatedTransfers=all.filter(e=>e.externalTransfer&&e.at===null).length
  const totalRetained=usage.reduce((sum,row)=>sum+(Number.isFinite(row.total)?row.total:0),0)
  const unscopedBaseline=baseline>0.000001&&(!usage.length||overview.consumption.total>totalRetained+0.000001)
  const refundUnallocated=all.filter(e=>e.refundUnallocated&&!e.refundExclusion).length
  const incompleteFor=period=>refundUnallocated>0||unscopedBaseline||usage.some(row=>consumptionOverlaps(row,period)&&pending(row))||
    all.some(e=>e.externalTransfer&&e.at===null&&(e.recordedAt==null||e.recordedAt>=period.start))||
    days.some(row=>row.source!=='sub2_daily'&&financeTime(row.day+'T12:00:00+08:00')>=period.start&&financeTime(row.day+'T12:00:00+08:00')<period.end)
  const periodIncomplete=mode!=='all'&&incompleteFor(range)
  if(periodIncomplete)summary.earnings={...summary.earnings,profitR:null,incomplete:true}
  for(const row of rows)if(row.day!=='未分期历史'&&incompleteFor(periodRange(mode==='all'?'month':'day',mode==='all'?row.day+'-01':row.day)))row.earnings={...row.earnings,profitR:null,incomplete:true}
  cashflowSummary(summary);rows.forEach(cashflowSummary)
  const snapshots=(history.snapshots||[]).filter(s=>{const at=financeTime(s.at);return at!==null&&at>=range.start&&at<range.end}).sort((a,b)=>financeTime(a.at)-financeTime(b.at))
  const first=snapshots[0],last=snapshots.at(-1)
  const firstLoss=first?financeOverview({...first,operations:data.operations||[]}).loss:null,lastLoss=last?financeOverview({...last,operations:data.operations||[]}).loss:null
  const samePolicies=JSON.stringify(first?.payment_policies||[])===JSON.stringify(last?.payment_policies||[])
  const lossChange=samePolicies&&first&&last&&financeTime(first.at)!==financeTime(last.at)&&firstLoss!==null&&lastLoss!==null?money(cents(lastLoss)-cents(firstLoss)):null
  const openedRows=openedAccountRows(openedCases,range,accountEarnings)
  return {range,openedAccounts:openedRows.length,openedAccountRows:openedRows,summary,events,rows,overview,baseline,refundUnallocated,dailyPending,dailyErrors,historicalPending,periodIncomplete,monthlyUndated,undatedTransfers,undated:all.filter(e=>e.at===null&&!e.month&&e.kind!=='consumption').length,lossChange,firstAt:first?.at,lastAt:last?.at,
    coverage:(history.usage_days||[]).map(r=>r.day).sort()[0]||null}
}

// Reuse the dated ledger events without loading daily usage or full historical
// snapshots. Missing dates stay unallocated; cash differences are never fees.
export function dailyFinanceCost(data, date=beijingDay()) {
  const range=periodRange('day',date)
  const all=financeEvents(data).filter(e=>e.kind!=='consumption')
  const events=all.filter(e=>e.at!==null&&e.at>=range.start&&e.at<range.end)
  const earnings=cashflowSummary(summarizeEvents(events)).earnings
  if(all.some(e=>e.refundUnallocated)){earnings.costUSD=null;earnings.costR=null;earnings.costIncomplete=true;earnings.profitR=null;earnings.incomplete=true}
  if(cents(data.recharge_ledger?.amount)===null){
    earnings.rechargeR=null
  }
  return {date,earnings,undated:all.filter(e=>e.at===null&&(!e.month||e.month===date.slice(0,7))).length}
}

export function financeEventPeriod(event,mode) {
  if(event.month)return mode==='all'?event.month:event.month+'（日期未记录）'
  return event.at===null?'未分期历史':mode==='all'?beijingDay(event.at).slice(0,7):beijingDay(event.at)
}
