const {test} = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const fs = require('node:fs');

test('channel search combines with TV/radio and survives refresh', async () => {
 const source = fs.readFileSync('http.go', 'utf8');
 const listeners = {};
 const input = {value: '', addEventListener: (event, fn) => listeners[event] = fn};
 const type = {value: 'all', addEventListener: (event, fn) => listeners[event] = fn};
 const rows = [
  {dataset: {search: '1000 news tv', radio: 'false'}},
  {dataset: {search: '2000 news radio', radio: 'true'}},
 ];
 const table = {querySelectorAll: () => rows, dispatchEvent() {}};
 const empty = {};
 const nodes = {'#channel-search': input, '#channel-type': type, '#chans': table, '#channel-empty': empty};
 const context = vm.createContext({$: s => nodes[s], esc: String, Event, fetch: async () => ({json: async () => []})});
 vm.runInContext(source.slice(source.indexOf('function filterChannels(){'), source.indexOf("$('#chans').addEventListener('click'")), context);
 input.value = '  NEWS  ';
 listeners.input();
 assert.ok(rows.every(row => !row.hidden));
 type.value = 'true';
 listeners.change();
 assert.deepEqual(rows.map(row => row.hidden), [true, false]);
 type.value = 'false';
 await vm.runInContext('chans()', context);
 assert.deepEqual(rows.map(row => row.hidden), [false, true]);
 input.value = '2000';
 listeners.input();
 assert.equal(empty.hidden, false);
 type.value = 'all';
 listeners.change();
 assert.deepEqual(rows.map(row => row.hidden), [true, false]);
 input.value = '';
 listeners.input();
 assert.ok(rows.every(row => !row.hidden));
});

test('a failed Plex toggle is reported and reverted', async () => {
 const source = fs.readFileSync('http.go', 'utf8');
 let change, ok = false;
 const alerts = [];
 const context = vm.createContext({
  $: () => ({addEventListener: (event, fn) => change = fn}), alert: text => alerts.push(text), status: async () => {},
  fetch: async () => ({ok, text: async () => 'disk full'}),
 });
 vm.runInContext(source.slice(source.indexOf("$('#chans').addEventListener('change'"), source.indexOf('async function updateLogo')), context);
 const target = {checked: true, dataset: {id: '1.2.3'}};
 await change({target});
 assert.equal(target.checked, false);
 assert.match(alerts[0], /disk full/);
 ok = true;
 target.checked = true;
 await change({target});
 assert.equal(target.checked, true);
 assert.equal(alerts.length, 1);
});
