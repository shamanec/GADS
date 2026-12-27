import {test} from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import vm from 'node:vm';

// Load the shipped plugin with its external imports replaced, as lifecycle.test.js does
function fixture(lockedCapabilities) {
    const source = readFileSync(new URL('../gads-appium-plugin.js', import.meta.url), 'utf8')
        .replace(/^import .*;$/gm, '')
        .replace('export { GadsAppium };', 'globalThis.Plugin = GadsAppium;');
    const warnings = [];
    const context = vm.createContext({BasePlugin: class {}, logger: {getLogger: () => ({debug() {}, warn(m) {warnings.push(m);}})}});
    vm.runInContext(source, context);
    const Plugin = context.Plugin;
    Plugin.cfg = {udid: 'device-a', lockedCapabilities};
    Plugin.apiClient = {async addSession() {}, async removeSession() {}};
    // Returns the capabilities as Appium receives them after the plugin handler
    const create = async (caps, args = [caps, caps, caps]) => {
        let seen;
        await new Plugin().createSession(async () => {seen = structuredClone(caps); return {value: ['s', {}]};}, {}, ...args);
        return seen;
    };
    return {create, warnings};
}

const LOCKED = {'appium:suppressKillServer': true};

test('locked capability is set in alwaysMatch when the client does not send it', async () => {
    const f = fixture(LOCKED);
    const caps = await f.create({alwaysMatch: {platformName: 'Android'}, firstMatch: [{}]});
    assert.equal(caps.alwaysMatch['appium:suppressKillServer'], true);
    assert.equal(f.warnings.length, 0);
});

test('client values are removed from every place Appium reads them', async () => {
    const f = fixture(LOCKED);
    const caps = await f.create({
        alwaysMatch: {platformName: 'Android', 'appium:suppressKillServer': false, 'appium:options': {suppressKillServer: false}},
        firstMatch: [{'appium:suppressKillServer': false}, {'appium:options': {'appium:suppressKillServer': false, udid: 'x'}}],
    });
    assert.deepEqual(JSON.parse(JSON.stringify(caps)), {
        alwaysMatch: {platformName: 'Android', 'appium:suppressKillServer': true},
        firstMatch: [{}, {'appium:options': {udid: 'x'}}],
    });
    assert.equal(f.warnings.length, 1);
    assert.match(f.warnings[0], /\[suppressKillServer\] udid=device-a/);
});

test('missing alwaysMatch gets the locked capability', async () => {
    const f = fixture(LOCKED);
    const caps = await f.create({firstMatch: [{platformName: 'Android'}, {'appium:suppressKillServer': false}]});
    assert.deepEqual(JSON.parse(JSON.stringify(caps)), {
        firstMatch: [{platformName: 'Android'}, {}],
        alwaysMatch: {'appium:suppressKillServer': true},
    });
});

test('invalid alwaysMatch is left for Appium to reject', async () => {
    const f = fixture(LOCKED);
    const caps = await f.create({alwaysMatch: null, firstMatch: [{'appium:suppressKillServer': false}]});
    assert.deepEqual(JSON.parse(JSON.stringify(caps)), {alwaysMatch: null, firstMatch: [{'appium:suppressKillServer': false}]});
});

test('unprefixed capability outside options is left for Appium to reject', async () => {
    const f = fixture(LOCKED);
    const caps = await f.create({alwaysMatch: {suppressKillServer: false}});
    assert.equal(caps.alwaysMatch.suppressKillServer, false);
    assert.equal(caps.alwaysMatch['appium:suppressKillServer'], true);
});

test('client sending the locked value is not warned', async () => {
    const f = fixture(LOCKED);
    const caps = await f.create({alwaysMatch: {'appium:suppressKillServer': true}, firstMatch: [{}]});
    assert.equal(caps.alwaysMatch['appium:suppressKillServer'], true);
    assert.equal(f.warnings.length, 0);
});

test('capabilities are untouched without locked capabilities', async () => {
    const f = fixture(undefined);
    const input = {alwaysMatch: {'appium:suppressKillServer': false}, firstMatch: [{}]};
    const caps = await f.create(input);
    assert.deepEqual(JSON.parse(JSON.stringify(caps)), {alwaysMatch: {'appium:suppressKillServer': false}, firstMatch: [{}]});
});

test('non-W3C arguments are left alone', async () => {
    const f = fixture(LOCKED);
    const caps = await f.create({platformName: 'Android', 'appium:suppressKillServer': false});
    assert.deepEqual(JSON.parse(JSON.stringify(caps)), {platformName: 'Android', 'appium:suppressKillServer': false});
});

test('Appium 2 argument shape: only the W3C capabilities are changed', async () => {
    const f = fixture(LOCKED);
    const desired = {platformName: 'Android', 'appium:suppressKillServer': false};
    const w3c = {alwaysMatch: {'appium:suppressKillServer': false}, firstMatch: [{}]};
    const caps = await f.create(w3c, [desired, undefined, w3c]);
    assert.equal(caps.alwaysMatch['appium:suppressKillServer'], true);
    assert.equal(desired['appium:suppressKillServer'], false);
});
