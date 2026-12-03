import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  SEE_THROUGH_DEFAULT_OPACITY,
  SEE_THROUGH_KEY,
  getSeeThrough,
  parseSeeThrough,
  setSeeThrough,
  startSeeThrough,
  useSeeThroughStore,
} from './seeThrough.ts';

function memoryStore(initial: Record<string, string> = {}) {
  const items = new Map(Object.entries(initial));
  return {
    items,
    getItem: (key: string) => items.get(key) ?? null,
    setItem: (key: string, value: string) => void items.set(key, value),
  };
}

function fakeRoot() {
  const props = new Map<string, string>();
  const root = {
    dataset: {} as DOMStringMap,
    style: { setProperty: (name: string, value: string) => void props.set(name, value) },
  };
  return { root: root as unknown as HTMLElement, dataset: root.dataset, props };
}

test('nothing stored, or anything unreadable, is the mode off', () => {
  for (const raw of [null, '', 'nope', 'null', '42', '"on"']) {
    assert.deepEqual(parseSeeThrough(raw), { on: false, opacity: SEE_THROUGH_DEFAULT_OPACITY }, String(raw));
  }
});

test('the stored opacity is kept within 0 and 100, whole', () => {
  assert.deepEqual(parseSeeThrough('{"on":true,"opacity":0}'), { on: true, opacity: 0 });
  assert.deepEqual(parseSeeThrough('{"on":true,"opacity":140}'), { on: true, opacity: 100 });
  assert.deepEqual(parseSeeThrough('{"on":true,"opacity":-3}'), { on: true, opacity: 0 });
  assert.deepEqual(parseSeeThrough('{"on":true,"opacity":33.6}'), { on: true, opacity: 34 });
  assert.deepEqual(parseSeeThrough('{"on":"yes","opacity":"50"}'), { on: false, opacity: SEE_THROUGH_DEFAULT_OPACITY });
});

test('start applies the remembered choice to the page', () => {
  const store = memoryStore({ [SEE_THROUGH_KEY]: '{"on":true,"opacity":35}' });
  useSeeThroughStore(store);
  const { root, dataset, props } = fakeRoot();
  startSeeThrough(root);
  assert.equal(dataset.seeThrough, 'on');
  assert.equal(props.get('--see-through'), '0.35');
  assert.deepEqual(getSeeThrough(), { on: true, opacity: 35 });
});

test('a change is applied and remembered; turning it off keeps the opacity', () => {
  const store = memoryStore();
  useSeeThroughStore(store);
  const { root, dataset, props } = fakeRoot();
  startSeeThrough(root);
  assert.equal('seeThrough' in dataset, false);

  setSeeThrough({ on: true });
  assert.equal(dataset.seeThrough, 'on');
  assert.deepEqual(JSON.parse(store.items.get(SEE_THROUGH_KEY)!), { on: true, opacity: SEE_THROUGH_DEFAULT_OPACITY });

  setSeeThrough({ opacity: 0 });
  assert.equal(props.get('--see-through'), '0');
  assert.equal(dataset.seeThrough, 'on');

  setSeeThrough({ on: false });
  assert.equal('seeThrough' in dataset, false);
  assert.deepEqual(JSON.parse(store.items.get(SEE_THROUGH_KEY)!), { on: false, opacity: 0 });
});

test('storage that throws keeps the choice for the page', () => {
  useSeeThroughStore({
    getItem: () => {
      throw new Error('blocked');
    },
    setItem: () => {
      throw new Error('blocked');
    },
  });
  const { root, dataset } = fakeRoot();
  startSeeThrough(root);
  setSeeThrough({ on: true, opacity: 50 });
  assert.equal(dataset.seeThrough, 'on');
  assert.deepEqual(getSeeThrough(), { on: true, opacity: 50 });
});

test('the window is told to clear its ground when the mode turns on, and only then', () => {
  useSeeThroughStore(memoryStore({ [SEE_THROUGH_KEY]: '{"on":false,"opacity":30}' }));
  const calls: boolean[] = [];
  startSeeThrough(fakeRoot().root, (clear) => calls.push(clear));
  assert.deepEqual(calls, [false]); // at start: the window keeps its opaque ground
  setSeeThrough({ on: true });
  setSeeThrough({ opacity: 0 });
  setSeeThrough({ opacity: 70 });
  assert.deepEqual(calls, [false, true]); // the slider does not touch the window
  setSeeThrough({ on: false });
  assert.deepEqual(calls, [false, true, false]);
});
