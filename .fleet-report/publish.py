"""Publish a checked-in capture from the three lab runners using release point semantics."""
import gzip
import json
import sys
from pathlib import Path
from datetime import datetime, timezone
root = Path(__file__).resolve().parent
sys.path.insert(0,str(root.parent/'gpu_perf_scripts/calibration/release'))
import workflow as w
import report_db as db
revision='c9ae7dc1cf9b914090478fa396b02df8dea06898'
key='mgpusim-mi300x-preview-c9ae7dc1'
series=w.read_reference(w.REFERENCES)['series']
definitions=w.benchmark_definitions(series)
progress=w.queued_progress(series)
progress['started_at']='2026-12-05T01:17:02+00:00'
db.open_run(key,w.report_header('v5.6.0 preview · lab fleet',revision),definitions,progress)
batch=json.loads((root/'batch.json').read_text())
cases={i:{c['case']:c for c in s['cases']} for i,s in enumerate(series)}
labels={}
points=[]
for name in batch['chunks']:
 with gzip.open(root/name,'rt') as f:
  for line in f:
   i,cid,result=json.loads(line)
   s=series[i]
   if i not in labels: labels[i]=w.series_launch_groups(s,definitions[s['benchmark']])
   points.extend(w.case_points(s,cases[i][cid],result,labels[i]))
   while len(points)>=1500:
    db.put_points(key,points[:1500])
    del points[:1500]
if points: db.put_points(key,points)
if batch['final']: db.finish_run(key,'completed',None)
print(key, batch)
