import test from 'node:test';
import assert from 'node:assert/strict';
import { readExport } from '../src/utils/taskExport.js';

function page(data, count = 1, next = -1) {
  return {data, headers: {
    'x-task-state': 'completed', 'x-export-verified': 'page',
    'x-export-consistency': 'complete', 'x-next-offset': String(next),
    'x-task-total': '2', 'x-task-completed': '2', 'x-result-count': String(count)
  }};
}

function download(pages, options) {
  return readExport({get: async () => pages.shift()}, {id:'parent', state:'completed', total:2}, options);
}

const header = 'Domain,Message\n';
const first = () => page(header + 'a.com,ok\n', 1, 1);

test('a missing row fails before progress even if the next page has an extra row', async () => {
  const progress = [];
  await assert.rejects(download([
    page(header, 1, 1), page(header + 'a.com,ok\nb.com,ok\n')
  ], {progress: count => progress.push(count)}), /应导出/);
  assert.deepEqual(progress, []);
});

test('embedded newlines cannot mask missing records or unclosed quotes', async () => {
  await assert.rejects(download([page(header + 'a.com,"one\ntwo"\n', 2)]), /应导出/);
  await assert.rejects(download([first(), page(header + 'b.com,"unfinished""\n')]), /引号/);
});

test('later pages must keep the same header and field count', async () => {
  for (const row of ['b.com\n', 'b.com,"ok",extra\n']) {
    await assert.rejects(download([first(), page(header + row)]), /列数/);
  }
  await assert.rejects(download([first(), page('Message,Domain\nok,b.com\n')]), /表头/);
});

test('preserves quoted CSV and separates pages when a final newline is absent', async () => {
  const title = 'Domain,Message\r\n';
  const row = 'a.com,"one, ""two""\r\nthree"';
  const result = await download([page(title + row, 1, 1), page(title + 'b.com,')]);
  assert.equal(result.count, 2);
  assert.equal(await new Blob(result.chunks).text(), title + row + '\r\nb.com,');
});

test('filtered exports allow empty pages and check each matched row', async () => {
  const filtered = (data) => {
    const pages = [page(header, 0, 1), page(data)];
    for (const p of pages) {
      Object.assign(p.headers, {'x-result-statuses':'error', 'x-matched-total':'1'});
    }
    return download(pages, {status:'error'});
  };
  assert.equal((await filtered(header + 'b.com,timeout\n')).count, 1);
  await assert.rejects(filtered(header), /应导出/);
});
