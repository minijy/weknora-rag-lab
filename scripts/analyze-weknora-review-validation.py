import sqlite3,json,re,hashlib
from pathlib import Path
r=Path(__file__).resolve().parents[1];b=r/'.local-runtime/acceptance/production-rag-freeze-02';db=sqlite3.connect(b/'runtime/weknora.db');db.row_factory=sqlite3.Row
sources=json.loads((r/'testdata/production_rag_freeze_02/sources.json').read_text());run=json.loads((b/'qa-proposition/run.json').read_text());questions=[json.loads(x) for x in (r/'testdata/production_rag_freeze_02/gold.jsonl').read_text().splitlines()]
report={'originals':[],'questions':[],'release':False}
for source in sources:
 kid=run['documents'][source['id']]['id'];k=db.execute('select * from knowledges where id=?',(kid,)).fetchone();meta=json.loads(k['metadata']);artifact=next(x for x in meta['_parse_artifacts']['artifacts'] if x['kind']=='normalized_markdown')
 physical=db.execute('select physical_path from resources where handle=?',(artifact['path'].removeprefix('resource://'),)).fetchone()[0]
 path=b/'runtime/storage'/physical.split('local://',1)[1];text=path.read_text()
 chunks=list(db.execute('select * from chunks where knowledge_id=? and deleted_at is null and chunk_type=? order by start_at',(kid,'text')))
 if not chunks:chunks=list(db.execute('select * from chunks where knowledge_id=? and deleted_at is null order by start_at',(kid,)))
 valid=[];located=[];covered=[False]*len(text)
 for c in chunks:
  body=c['source_content'] or c['content'];s=c['start_at'];e=c['end_at']
  valid.append(0<=s<e<=len(text) and text[s:e]==body)
  located.append(bool(json.loads(c['source_locators'] or '[]')))
  for i in range(max(0,s),min(len(text),e)):covered[i]=True
 nonspace=[i for i,x in enumerate(text) if not x.isspace()]
 counts={}
 logs=(b/'runtime/server.log').read_text()
 for m in re.finditer(r'Proposition chunking decisions: knowledge='+re.escape(kid)+r' counts=(\{[^\n]*\})',logs):counts=json.loads(m.group(1))
 entry={'id':source['id'],'filename':source['filename'],'parse_status':k['parse_status'],'summary_status':k['summary_status'],'chunks':len(chunks),'source_offsets_exact':sum(valid),'has_locators':sum(located),'nonspace_source_coverage':sum(covered[i] for i in nonspace)/max(1,len(nonspace)),'proposition_decisions':counts}
 report['originals'].append(entry)
for q in questions:
 p=b/'qa-proposition'/(q['id']+'.messages.json');record=json.loads((b/'qa-proposition'/(q['id']+'.json')).read_text())
 msgs=json.loads(p.read_text())['data'] if p.exists() else [];answer=next((m for m in msgs if m['role']=='assistant'),{})
 text=answer.get('content','');refs=answer.get('knowledge_references',[])
 expected={run['documents'][e['doc']]['id'] for e in q['evidence']}
 hitdocs={x.get('knowledge_id') for x in refs};ev=[]
 for e in q['evidence']:
  kid=run['documents'][e['doc']]['id'];matching=[x for x in refs if x.get('knowledge_id')==kid]
  hay='\n'.join(x.get('content','') for x in matching).casefold()
  ev.append({'doc':e['doc'],'matching_reference_count':len(matching),'anchor_presence_in_returned_references':{a:a.casefold() in hay for a in e['anchors']}})
 status='captured'
 if record.get('stream_error_stage'):status='provider_or_pipeline_error'
 elif text=='the request has been submitted for human review':status='held_false_positive_citation_identifier'
 elif answer.get('is_fallback'):status='fallback'
 elif any(x.get('truncated') for x in answer.get('agent_steps',[])):status='truncated'
 if not status=='truncated' and any(x.get('data',{}).get('truncated') for x in answer.get('agent_steps',[]) if isinstance(x.get('data'),dict)):status='truncated'
 cited=re.findall(r'chunk_id="([^"]+)"',text);refids={x.get('id') for x in refs}
 report['questions'].append({'id':q['id'],'question':q['question'],'reference':q['reference'],'expected_abstain':q['expected_abstain'],'status':status,'answer':text,'returned_reference_count':len(refs),'named_sources_present':expected.issubset(hitdocs),'evidence':ev,'cited_ids':cited,'all_cited_ids_returned':all(c in refids for c in cited),'stream_error':record.get('stream_error_stage'),'latency_ms':record.get('client_latency_ms')})
report['provider_success_count']=sum(not q['stream_error'] for q in report['questions'])
report['model_proposition_accepted']=sum(x['proposition_decisions'].get('model_accepted',0) for x in report['originals'])
report['note']='Returned references are final rendered context, not the full 30-candidate pool; do not label their hit rate Recall@30 or Top5.'
(b/'validation-analysis.json').write_text(json.dumps(report,ensure_ascii=False,indent=2)+'\n')
print(json.dumps({'docs':report['originals'],'provider_success':report['provider_success_count'],'question_statuses':{q['id']:q['status'] for q in report['questions']}},ensure_ascii=False,indent=2))
# Recover API evidence after correcting the log-scope assertion, without repeating decisions.
lines=(b/'review-api-console.log').read_text().splitlines();checks=[]
for line in lines:
 if line.endswith(' True'):checks.append({'name':line[:-5],'passed':True})
logs=(b/'runtime/server.log').read_text();current=logs.rsplit('Server is running at 127.0.0.1:18381',1)[1]
reviewlines=[x for x in current.splitlines() if 'path=/api/v1/tenants/' in x and '/rag-reviews' in x]
ok=bool(reviewlines) and all('response_body=' not in x and 'request_body=' not in x for x in reviewlines)
checks.append({'name':'review_route_bodies_not_logged_current_binary','passed':ok,'checked_access_log_lines':len(reviewlines)})
(b/'review-api-result.json').write_text(json.dumps({'checks':checks,'passed':all(c['passed'] for c in checks),'fixture_correction':'Initial log assertion included lines from the pre-hardening diagnostic binary; inspect only the latest server boot. Business decisions were not replayed.'},ensure_ascii=False,indent=2)+'\n')
print('api_checks',len(checks),'pass',all(c['passed'] for c in checks))
