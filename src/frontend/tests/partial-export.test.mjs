import test from 'node:test';
import assert from 'node:assert/strict';
import { readExport } from '../src/utils/taskExport.js';

async function exportPages(pages,task={id:'large-task',state:'canceled'},options) {
  const offsets = [];
  const result = await readExport({ get: async (_, {params}) => {
    offsets.push(params.offset);
    assert.ok(pages.length, 'past the cursor');
    return pages.shift();
  }}, task, options);
  return {offsets, csv: await new Blob(result.chunks).text(), filename: result.filename};
}
const page = (count, completed, next, state = 'canceled', data = 'Domain,Message\n') => ({
  data, headers: {'x-result-count': String(count), 'x-task-completed': String(completed),
    'x-next-offset': String(next), 'x-task-state': state}
});

test('partial export ends after existing results, including multiline CSV fields', async () => {
  const result = await exportPages([page(853, 853, -1, 'canceled', 'Domain,Message\na.com,"line one\nline two"\n')]);
  assert.deepEqual(result.offsets, [0]); assert.match(result.csv, /line one\nline two/);
});

test('sparse out-of-order results are not skipped on an empty page', async () => {
  const result = await exportPages([page(1, 2, 1000), page(0, 2, 2000), page(1, 2, -1)]);
  assert.deepEqual(result.offsets, [0, 1000, 2000]);
});

test('running tasks still follow the cursor after reaching the reported count', async () => {
  const result = await exportPages([page(1, 1, 1000, 'running'), page(1, 2, -1, 'running')]);
  assert.deepEqual(result.offsets, [0, 1000]);
});

test('older servers without count headers retain cursor pagination', async () => {
  const result = await exportPages([
    {data: 'Domain\na.com\n', headers: {'x-next-offset': '1000'}},
    {data: 'Domain\nb.com\n', headers: {'x-next-offset': '-1'}}
  ]);
  assert.deepEqual(result.offsets, [0, 1000]); assert.equal(result.csv, 'Domain\na.com\nb.com\n');
});

test('completed exports verify coverage, filtering and cursors', async () => {
  const full = {state:'completed',id:'parent',total:2};
  const verified = (n=1) => {
    const p = page(n,2,-1,'completed','Domain,Message\n' + ['a.com,ok\n','b.com,ok\n'].slice(0,n).join(''));
    Object.assign(p.headers,{'x-task-total':'2','x-export-verified':'page','x-export-consistency':'complete'});
    return p;
  };
  await assert.rejects(exportPages([verified()],full),/应导出/);
  await assert.rejects(exportPages([verified()],full,{status:'not_found'}),/筛选条件/);
  await assert.rejects(exportPages([verified(2)],full,{includeRegistrar:true}),/注册商列/);
  const filtered=verified();
  Object.assign(filtered.headers,{'x-result-statuses':'not_found','x-matched-total':'1'});
  assert.equal((await exportPages([filtered],full,{status:'not_found'})).filename,'powerwhois-parent-not_found.csv');
  await assert.rejects(exportPages([page(0,1,0)]),/分页/);
  const merged=verified(2);
  Object.assign(merged.headers,{'x-parent-task-id':'parent','x-retry-task-id':'child','x-next-child-offset':'1','x-retry-total':'1','x-remaining-errors':'0','x-replaced-count':'1'});
  assert.match((await exportPages([merged],{...full,id:'child',parentTaskId:'parent',total:1},{merge:true})).filename,/merged/);
});
