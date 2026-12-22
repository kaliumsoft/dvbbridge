const {test} = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const fs = require('node:fs');

function setup({mse = true, clipboard = false} = {}) {
 const calls = [];
 const playerEvents = {};
 const timers = new Map();
 const element = () => ({
  dataset: {}, style: {}, listeners: {}, textContent: '',
  addEventListener(name, fn, opts) {
   this.listeners[name] = fn;
   opts?.signal.addEventListener('abort', () => { delete this.listeners[name]; });
  },
  setAttribute() {}, removeAttribute(name) { calls.push('remove ' + name); },
  pause() { calls.push('pause'); }, load() { calls.push('media load'); },
  play() { return Promise.resolve(); }, canPlayType() { return 'maybe'; },
  select() {}, remove() {}, focus() {},
 });
 const nodes = Object.fromEntries(['#viewer', '[role=status]', '#viewer-stop', '#viewer-play', '#viewer-copy', 'a', 'h3', 'audio', 'video', '#chans', '#viewer-audio'].map(k => [k, element()]));
 nodes['#viewer'].querySelector = k => nodes[k];
 Object.defineProperty(nodes.a, 'href', {
  get() { return this.url; }, set(value) { this.url = new URL(value, 'http://tuner:5004/').href; },
 });
 const navigator = clipboard ? {clipboard: {async writeText(value) { calls.push(['clipboard', value]); }}} : {};
 vm.runInNewContext(fs.readFileSync('web/viewer.js', 'utf8'), {
  document: {
   querySelector: k => nodes[k], createElement: element,
   body: {appendChild(field) { calls.push(['copy value', field.value]); }},
   execCommand(cmd) { calls.push(cmd); return true; },
  }, navigator, URL, AbortController,
  setTimeout(fn) { const key = {}; timers.set(key, fn); return key; },
  clearTimeout(key) { timers.delete(key); },
  window: {
   MediaSource: {isTypeSupported: () => false},
   location: {href: 'http://tuner:5004/'}, addEventListener() {},
   mpegts: mse ? {
    getFeatureList: () => ({mseLivePlayback: true}), Events: {ERROR: 'error', MEDIA_INFO: 'media_info'},
    ErrorDetails: {MEDIA_MSE_ERROR: 'MediaMSEError'},
    createPlayer() {
     calls.push('create');
     return {
      on(event, fn) { playerEvents[event] = fn; }, attachMediaElement() {}, load() {},
      unload() { calls.push('unload'); throw Error('broken player'); },
      detachMediaElement() { calls.push('detach'); }, destroy() { calls.push('destroy'); },
     };
    },
   } : undefined,
  },
 });
 const button = element();
 button.dataset = {play: '/stream/8916.18.101', name: 'LA SÉPTIMA', radio: 'false'};
 const click = (button, selector) => nodes['#chans'].listeners.click({target: {closest: s => s === selector ? button : null}});
 return {calls, nodes, button, timers, click, playerEvents};
}

test('Stop releases a failed player and permits retry during startup', () => {
 const {calls, nodes, button, timers, click} = setup();
 click(button, 'button[data-play]');
 assert.equal(button.textContent, 'Stop');
 click(button, 'button[data-play]');
 assert.equal(button.textContent, 'Play');
 assert.equal(nodes['#viewer-stop'].disabled, true);
 for (const step of ['pause', 'unload', 'detach', 'destroy', 'remove src', 'media load']) assert.ok(calls.includes(step), step);
 assert.equal(timers.size, 0);
 assert.deepEqual(Object.keys(nodes.video.listeners), []);
 click(button, 'button[data-play]');
 assert.equal(button.textContent, 'Stop');
 assert.equal(calls.filter(c => c === 'create').length, 2);
 nodes['#viewer-stop'].listeners.click();
 assert.equal(button.textContent, 'Play');
});

test('native playback clears the media source on Stop', () => {
 const {calls, nodes, button, click} = setup({mse: false});
 click(button, 'button[data-play]');
 nodes['#viewer-stop'].listeners.click();
 assert.ok(calls.includes('remove src'));
 assert.ok(calls.includes('media load'));
 assert.equal(button.textContent, 'Play');
});

test('panel Play retries the selected channel after failure and manual Stop', () => {
 const {calls, nodes, button, click, playerEvents} = setup();
 click(button, 'button[data-play]');
 assert.equal(nodes['#viewer-play'].disabled, true);
 playerEvents.error('MediaError', 'decode error');
 assert.equal(nodes['#viewer-stop'].disabled, true);
 assert.equal(nodes['#viewer-play'].disabled, false);
 nodes['#viewer-play'].listeners.click();
 assert.equal(calls.filter(c => c === 'create').length, 2);
 assert.equal(nodes.a.href, 'http://tuner:5004/stream/8916.18.101');
 assert.equal(nodes['#viewer-play'].disabled, true);
 nodes['#viewer-stop'].listeners.click();
 assert.equal(nodes['#viewer-play'].disabled, false);
 nodes['#viewer-play'].listeners.click();
 assert.equal(calls.filter(c => c === 'create').length, 3);
});

for (const clipboard of [false, true]) test(`copy stream URL directly with Clipboard API ${clipboard}`, async () => {
 const {calls, nodes, click} = setup({clipboard});
 const button = {dataset: {copy: '/stream/8916.18.101'}, focus() {}};
 click(button, 'button[data-copy]');
 await new Promise(resolve => setImmediate(resolve));
 assert.equal(button.textContent, 'Copied!');
 assert.ok(calls.some(c => Array.isArray(c) && c[1] === 'http://tuner:5004/stream/8916.18.101'));
 if (!clipboard) assert.ok(calls.includes('copy'));
 assert.equal(nodes['#viewer'].hidden, undefined);
});

 test('unsupported audio is explained without stopping video', () => {
 const {nodes, button, click, playerEvents} = setup();
 click(button, 'button[data-play]');
 playerEvents.media_info({hasAudio: true, audioCodec: 'ec-3'});
 assert.match(nodes['#viewer-audio'].textContent, /cannot decode.*ec-3/);
 assert.equal(button.textContent, 'Stop');
 });

test('playback follows the channel when the table is rebuilt', () => {
 const {calls, nodes, button, click, playerEvents} = setup();
 const rebuild = () => {
  const fresh = {...button, textContent: 'Play', dataset: {...button.dataset}};
  nodes['#chans'].querySelectorAll = () => [{dataset: {play: '/stream/other'}}, fresh];
  nodes['#chans'].listeners.refresh();
  return fresh;
 };
 click(button, 'button[data-play]');
 const second = rebuild();
 assert.equal(second.textContent, 'Stop');
 playerEvents.error('MediaError', 'MediaMSEError');
 assert.equal(second.textContent, 'Stop');
 assert.equal(calls.filter(c => c === 'create').length, 2);
 click(second, 'button[data-play]');
 assert.equal(second.textContent, 'Play');
 assert.equal(calls.filter(c => c === 'create').length, 2);
 const third = rebuild();
 assert.equal(third.textContent, 'Play');
 nodes['#viewer-play'].listeners.click();
 assert.equal(third.textContent, 'Stop');
});
