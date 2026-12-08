import assert from 'node:assert/strict'
import { accountEarnings, createAccountEarnings } from '../src/ejh-account-profit.js'
import { financeReport, prepareFinanceReport } from '../src/ejh-finance.js'
import { applyPaymentPolicies } from '../src/payment-only.js'
import { applyRefundFeeOverrides } from '../src/ejh-refund-cost.js'

const at='2026-11-19T12:00:00+08:00'
const row={id:'order',email:'one@example.test',card_id:'card',payment_status:'success',opened_at:at,state:'returned',consumption_total:88.6245,charge:{id:'auth',type:'1',status:'1',card_amount:'765',card_currency:'PHP'},returns:[{id:'return',card_id:'card',confirmed:true,confirmed_amount:'765',confirmed_currency:'PHP',reversal_fee:{percent:6},trade:{tradeNo:'return',tradeType:'2',tradeStatus:'2',cardAmount:'765',cardCurrency:'PHP'}}]}
const cards=[{id:'card',remote:{orderNo:'opening'}}]
const operations=[{id:'open',order_no:'opening',method:'open',status:'completed',result:{cardAmount:'1000',cardCurrency:'PHP',billAmount:'100',billCurrency:'USD'}}]
const expected={consumptionR:'88.6245',consumptionNotPushed:false,profitR:'57.8715',estimated:true,reason:'',returnFees:[{kind:'reversal',amountR:'30.7530',estimated:true,reason:''}],usage:{amountR:'0.0000',estimated:false,reason:''}}
assert.deepEqual(accountEarnings(row,cards,operations),expected,'screenshot: 88.6245 - 4.59 * 6.7')
assert.equal(accountEarnings({...row,consumption_total:0},cards,operations).profitR,'-30.7530')
assert.equal(accountEarnings({...row,consumption_total:null},cards,operations).profitR,null)
assert.equal(accountEarnings({...row,consumption_total:null,consumption_state:'not_pushed'},cards,operations).profitR,'-30.7530')
assert.equal(accountEarnings({...row,consumption_total:null,consumption_state:'not_pushed'},cards,operations).consumptionR,null)
assert.equal(accountEarnings({...row,consumption_state:'not_pushed'},cards,operations).consumptionNotPushed,false)
assert.equal(accountEarnings(row,[],[]).reason,'费用待核实')
assert.equal(accountEarnings(row,cards,operations,[],20).profitR,'57.8715','locked rate wins over current rate')
assert.equal(accountEarnings({...row,merchant_fee_usd:'1.00'},cards,operations).profitR,'51.1715')
assert.equal(accountEarnings({...row,returns:row.returns.map(r=>({...r,confirmed:false}))},cards,operations).profitR,null)
assert.equal(accountEarnings(row,[],[]).returnFees[0].amountR,null,'missing FX must not display a zero fee')
assert.equal(accountEarnings({...row,returns:row.returns.map(r=>({...r,confirmed:false}))},cards,operations).returnFees[0].reason,'待核实')
const used={...row,returns:row.returns.map(r=>({...r,confirmed_amount:'755',trade:{...r.trade,cardAmount:'755'}}))}
assert.equal(accountEarnings(used,cards,operations).usage.amountR,'6.7000','payment 765 minus confirmed return 755, using the original opening rate')
const refunded={...used,returns:used.returns.map(r=>({...r,trade:{...r.trade,tradeType:'5'}}))}
assert.equal(accountEarnings(refunded,cards,operations).returnFees[0].kind,'refund')
assert.equal(accountEarnings(refunded,cards,operations).returnFees[0].amountR,'30.3510','refund fee shares the account balance calculation')
assert.deepEqual(accountEarnings({...row,state:'waiting',returns:[]},cards,operations).usage,{amountR:null,estimated:false,reason:'未回款'})

const trade=(id,type,amount)=>({id,card_id:'card',trade:{tradeNo:id,authCode:'auth',tradeType:type,tradeStatus:'2',cardAmount:amount,cardCurrency:'USD',billAmount:amount,billCurrency:'USD'}})
const charged={...row,returns:[],consumption_total:100,charge:{id:'charge',trade_no:'charge',type:'1',status:'2',card_amount:'10',card_currency:'USD'}}
const trades=[trade('charge','1','10'),trade('clear','4','10')]
assert.equal(accountEarnings(charged,cards,operations,trades).profitR,'33.0000')
assert.equal(accountEarnings({...charged,pro_dead:{at}},cards,operations,trades).profitR,'33.0000','dead principal and clearing counted once')
assert.equal(accountEarnings({...charged,payment_only:true},cards,operations,trades).profitR,'100.0000','same exclusion as account detail')
assert.equal(accountEarnings({...charged,state:'waiting',requested_at:at},cards,operations,trades).profitR,'100.0000','full capture awaiting refund is recoverable principal')

const data={cases:[row],cards,operations,trades:[],recharge_ledger:{amount:'0'}}
const original=structuredClone(data)
const prepared=prepareFinanceReport(data)
const reportExpected={...expected,openingR:'3.3500',profitR:'54.5215'}
for(const mode of ['day','week','month','all'])assert.deepEqual(financeReport(data,{},mode,'2026-11-19',prepared).openedAccountRows[0].earnings,reportExpected)
assert.equal(financeReport(data,{},'day','2026-11-18',prepared).openedAccounts,0)
assert.deepEqual(data,original,'calculation is read-only')
assert.deepEqual(prepared.accountEarnings(row),expected,'opening allocation does not mutate cached account detail')
const zeroFeeRow={...row,charge:null,returns:[],consumption_total:5.3057}
for(const [consumption,profit] of [[5.3057,'1.9557'],[0,'-3.3500'],[3.35,'0.0000'],[null,null]]){
 const sample={...data,cases:[{...zeroFeeRow,consumption_total:consumption}]}
 const report=financeReport(sample,{},'all')
 assert.equal(report.openedAccountRows[0].earnings.openingR,'3.3500')
 assert.equal(report.openedAccountRows[0].earnings.profitR,profit,'fixed fee, exact decimals, zero and unknown')
}
const twoAccounts={...data,cases:[zeroFeeRow,{...zeroFeeRow,id:'archived',email:'archived@example.test',deleted:true}]}
const both=financeReport(twoAccounts,{},'all')
assert.equal(both.openedAccounts,2)
assert.deepEqual(both.openedAccountRows.map(r=>r.earnings.profitR),['1.9557','1.9557'])
assert.equal(both.openedAccountRows.filter(r=>r.deleted).length,1)
const withoutRows=financeReport(data,{},'all', {...prepared,openedCases:[]})
const withRows=financeReport(data,{},'all',prepared)
for(const key of ['summary','rows','overview','events'])assert.deepEqual(withRows[key],withoutRows[key],'account allocations never change financial totals')
const repeat={...data,cases:[row,{...row,id:'new',opened_at:'2026-11-20T01:00:00+08:00',consumption_total:10}]}
assert.equal(financeReport(repeat,{},'day','2026-11-19').openedAccountRows[0].earnings.consumptionR,'88.6245')
assert.equal(financeReport(repeat,{},'all').openedAccountRows[0].earnings.consumptionR,'10.0000')
assert.equal(financeReport(repeat,{},'all').openedAccountRows[0].earnings.profitR,'-24.1030','duplicate openings allocate only once to the selected row')

// Indexed and complete evidence must agree, including orderNo-only FX lookup,
// duplicate transactions, payment policy, a deleted card and multiple cards.
for(const variant of [data,{...data,cards:[]}, {...data,cases:[charged],trades}, {...data,cases:[charged],trades,payment_policies:[{card_id:'card',mode:'payment_only'}]}]){
 const normalized=applyRefundFeeOverrides(applyPaymentPolicies(variant))
 normalized.trades.push(trade('unrelated','4','999'))
 normalized.trades.at(-1).card_id='unrelated'
 const indexed=createAccountEarnings(normalized)
 for(const account of normalized.cases){
  assert.deepEqual(indexed(account),accountEarnings(account,normalized.cards,normalized.operations,normalized.trades))
  assert.strictEqual(indexed(account),indexed(account),'date changes reuse cached earnings')
 }
}
console.log('Passed: account revenue/balance, screenshot, unknown/no-push/zero/negative, locked fees, clearing/dead/payment-only, opening-date selection, indexed evidence and immutability')
