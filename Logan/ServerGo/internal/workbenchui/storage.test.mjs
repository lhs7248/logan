import test from 'node:test';
import assert from 'node:assert/strict';
import {storageDescription} from './static/upload.mjs';

test('usage reports independent thresholds and rejects missing data',()=>{
 const usage={rawBytes:0,maxRawBytes:1048576,eventBytes:79,maxEventBytes:100};
 assert.match(storageDescription(usage),/原包 0 B \/ 1 MiB/);
 assert.doesNotMatch(storageDescription(usage),/80%|已达/);
 assert.match(storageDescription({...usage,eventBytes:80}),/80%/);
 assert.match(storageDescription({...usage,eventBytes:101}),/已达上限/);
 assert.throws(()=>storageDescription({}));
});
