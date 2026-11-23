const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');

const bundlePath = 'web/mpegts.js';
const available = fs.existsSync(bundlePath);
// Real La 2 HD PMT: H.264 video; Spanish, original-language and AD E-AC-3;
// subtitles and teletext must not be mistaken for audio.
const pmt = Buffer.from('02b08c01f2d50000e191f0001be191f00628046400283f06e192f0127a04e0c410000504454143330a047370610006e193f0127a04e0c410000504454143330a047161610006e194f0120504454143330a04737061037a04e090100006e19cf00a5908737061100001000106e1a4f011560f73706109007370611088716161108905e1a9f0056f030010e5c4e72704', 'hex');

function parse(section) {
 const source = fs.readFileSync(bundlePath, 'utf8');
 const start = source.indexOf('t.prototype.parsePMT=function(');
 const end = source.indexOf(',t.prototype.parseSCTE35=', start);
 assert.ok(start >= 0 && end > start, 'pinned PMT parser must exist');
 function PMT() {
  this.common_pids = {};
  for (const key of ['pid_stream_type', 'pes_private_data_pids', 'smpte2038_pids', 'asynchronous_klv_pids', 'synchronous_klv_pids', 'timed_id3_pids', 'scte_35_pids', 'pgs_pids', 'pgs_langs']) this[key] = {};
 }
 const method = vm.runInNewContext('(' + source.slice(start + 't.prototype.parsePMT='.length, end) + ')', {
  I: PMT,
  L: {kH264: 27, kH265: 36, kADTSAAC: 15, kLOASAAC: 17, kAC3: 129, kEAC3: 135, kMPEG1Audio: 3, kMPEG2Audio: 4, kPESPrivateData: 6, kMetadata: 21, kSCTE35: 134, kPGS: 144},
  r: {default: {v() {}, e() {}}},
 });
 const demux = {program_pmt_map_: {}, current_program_: 498, dispatchPESPrivateDataDescriptor() {}};
 method.call(demux, section);
 return demux;
}

test('bundled player recognizes the live La 2 DVB E-AC-3 track', {skip: !available}, () => {
 const demux = parse(pmt);
 assert.equal(demux.pmt_.common_pids.eac3, 402);
 assert.equal(demux.pmt_.common_pids.h264, 401);
 assert.equal(demux.has_audio_, true);
 assert.equal(demux.has_video_, true);
});

test('bundled player also recognizes DVB AC-3 without changing track priority', {skip: !available}, () => {
 const section = Buffer.from(pmt);
 // Change the first track's descriptor from enhanced AC-3 to AC-3.
 section[section.indexOf(Buffer.from('7a04', 'hex'))] = 0x6a;
 const demux = parse(section);
 assert.equal(demux.pmt_.common_pids.ac3, 402);
 assert.equal(demux.pmt_.common_pids.eac3, undefined);
 assert.equal(demux.has_audio_, true);
});
