import { test } from '@fixtures';
import { APIResponse, expect as baseExpect, Page } from '@playwright/test';
import { randomUUID } from 'crypto';
import * as http from 'http';
import { AddressInfo } from 'net';
import { config } from '../config';
import { LoginPage } from '../pom/Login_page';
import { AdminMainPage } from '../pom/Admin_main_page';
import { apiCall, apiDeleteQuietly, apiExpect, createUser } from '../utils/adminApi';

/**
 * Coding sessions and agent traces link to each other's calls (Enterprise,
 * TAS-156). Real calls go through the gateway to a mock vendor, as Claude Code
 * sends them. Studio needs AGENT_TRACING_ENABLED=true and TEST_PROXY_URL its
 * embedded gateway. With TEST_EDGE_URL, a Microgateway of the same Studio with
 * tracing on, the calls also go through that. TEST_MOCK_UPSTREAM_HOST is as in
 * agent-tracing.spec.ts.
 */

test.skip(process.env.TEST_EDITION === 'ce', 'Enterprise only');
test.skip(!process.env.TEST_PROXY_URL, 'set TEST_PROXY_URL to the embedded gateway (PROXY_PORT)');

// CI compiles and serves the UI while it runs the tests.
const expect = baseExpect.configure({ timeout: 20_000 });

// The waits for the calls and their traces. Together they leave the rest of a
// test 150 s, so that a wait that fails says what it saw last.
const GATEWAY_WAIT = 60_000;
const TRACE_WAIT = 150_000;
const TEST_TIMEOUT = 360_000;

const MODEL = 'claude-e2e-links';
const gateways = [{ name: 'Studio', url: process.env.TEST_PROXY_URL! }];
if (process.env.TEST_EDGE_URL) gateways.push({ name: 'Microgateway', url: process.env.TEST_EDGE_URL });

interface Call {
    id: number;
    coding_session_id: number;
    turn_id: string;
    trace_session_id?: string;
    trace_span_id?: string;
}

/** One user's App, and what both views have of its session. */
interface Side {
    appId: number;
    secret: string;
    turns: string[]; // the prompt ID of each call, in order
    codingSession: number;
    calls: Call[];
}

async function login(page: Page, email: string) {
    const loginPage = new LoginPage(page);
    await loginPage.goto();
    await loginPage.login(email, config.password);
    await new AdminMainPage(page).dismissQuickStartModal();
}

/** A vendor that answers every message, until the returned func is called. */
async function mockAnthropic(): Promise<{ endpoint: string; close: () => void }> {
    const server = http.createServer((req, res) => {
        req.resume();
        req.on('end', () => {
            res.setHeader('Content-Type', 'application/json');
            res.end(JSON.stringify({
                id: 'msg_e2e', type: 'message', role: 'assistant', model: MODEL, stop_reason: 'end_turn', stop_sequence: null,
                content: [{ type: 'text', text: 'Done.' }], usage: { input_tokens: 20, output_tokens: 3 },
            }));
        });
    });
    const host = process.env.TEST_MOCK_UPSTREAM_HOST || '127.0.0.1';
    // A containerised Studio reaches the mock through the host gateway.
    await new Promise<void>((r) => server.listen(0, host === '127.0.0.1' ? host : '0.0.0.0', () => r()));
    return { endpoint: `http://${host}:${(server.address() as AddressInfo).port}`, close: () => server.close() };
}

/**
 * One request of an expect.poll, which stops at an error that is thrown. No
 * answer and a 5xx are returned, to be asked again; a 4xx is thrown, unless
 * notYet names it.
 */
async function ask(request: () => Promise<APIResponse>, notYet: number[] = []): Promise<{ body?: any; waiting?: string }> {
    let status = 0;
    let text = '';
    try {
        const res = await request();
        status = res.status();
        text = await res.text();
    } catch (error) {
        return { waiting: `no answer: ${error}` };
    }
    if (status < 300) return { body: JSON.parse(text) };
    const waiting = `${status} ${text.slice(0, 300)}`;
    if (status >= 500 || notYet.includes(status)) return { waiting };
    throw new Error(waiting);
}

const resource = (type: string, attributes: Record<string, unknown>) => ({ data: { type, attributes } });

// What the tests made, as paths of the API, to be deleted in this order.
const made: string[] = [];

/**
 * Two users, each with an App, send the same Claude Code session ID through the
 * gateway, taking turns, two calls each. The page must be an administrator's.
 */
async function twoUsersOneSessionId(page: Page, gateway: string): Promise<[Side, Side]> {
    const run = randomUUID().slice(0, 8);
    const vendor = await mockAnthropic();
    try {
        const llm = (await apiExpect(page, 'POST', '/api/v1/llms', 201, resource('llms', {
            name: `e2e links ${run}`, vendor: 'anthropic', api_endpoint: vendor.endpoint, api_key: 'e2e-upstream', default_model: MODEL,
            active: true, privacy_score: 50, allowed_models: [],
        }))).data;
        made.unshift(`/llms/${llm.id}`);
        const side = async (user: string): Promise<Side> => {
            const userId = await createUser(page, `links_${user}_${run}@tyk.io`, `Links ${user} ${run}`, config.password);
            made.push(`/users/${userId}`);
            const app = (await apiExpect(page, 'POST', '/api/v1/apps', 201, resource('apps', {
                name: `e2e links ${user} ${run}`, description: 'trace links e2e', user_id: userId, llm_ids: [Number(llm.id)],
            }))).data;
            made.unshift(`/apps/${app.id}`);
            const activated = await apiCall(page, 'POST', `/api/v1/apps/${app.id}/activate-credential`);
            expect(activated.status(), await activated.text()).toBeLessThan(300);
            const credential = await apiExpect(page, 'GET', `/api/v1/credentials/${app.attributes.credential_id}`, 200);
            return { appId: Number(app.id), secret: credential.data.attributes.secret, turns: [randomUUID(), randomUUID()], codingSession: 0, calls: [] };
        };
        const sides: [Side, Side] = [await side('a'), await side('b')];

        const session = randomUUID();
        const send = (s: Side, sessionId: string, prompt: string) =>
            page.request.post(`${gateway}/llm/rest/e2e-links-${run}/v1/messages`, {
                headers: {
                    Authorization: `Bearer ${s.secret}`, 'Content-Type': 'application/json', 'anthropic-version': '2023-06-01',
                    'User-Agent': 'claude-cli/2.1.358 (external, cli)', 'X-Claude-Code-Session-Id': sessionId,
                    'X-Claude-Code-Prompt-Id': prompt, 'X-Claude-Code-Request-Class': 'main',
                },
                data: { model: MODEL, max_tokens: 16, messages: [{ role: 'user', content: 'ping' }] },
            });
        // Studio's gateway learns of the new Apps at its next reload, a
        // Microgateway when its configuration is pushed. These calls have a
        // session of their own.
        if (gateway === process.env.TEST_EDGE_URL) {
            const pushed = await apiCall(page, 'POST', '/api/v1/edges/reload-all');
            expect(pushed.status(), await pushed.text()).toBeLessThan(300);
        }
        // Until then the credential or the LLM is unknown.
        await expect.poll(async () => {
            for (const s of sides) {
                const { waiting } = await ask(() => send(s, randomUUID(), randomUUID()), [401, 403]);
                if (waiting) return waiting;
            }
            return 'ready';
        }, { timeout: GATEWAY_WAIT, intervals: [1_000] }).toBe('ready');
        for (const turn of [0, 1]) {
            for (const s of sides) {
                const res = await send(s, session, s.turns[turn]);
                expect(res.status(), await res.text()).toBe(200);
            }
        }

        // Usage arrives first; the trace after the assembler's settle window
        // (30 s), and later on a busy machine.
        const day = (offset: number) => new Date(Date.now() + offset * 86_400_000).toISOString().slice(0, 10);
        const get = (path: string) => ask(() => apiCall(page, 'GET', `/api/v1/analytics/coding-sessions${path}`));
        await expect.poll(async () => {
            const seen: string[] = [];
            for (const s of sides) {
                const list = await get(`?start_date=${day(-1)}&end_date=${day(1)}&session_id=${session}&app_id=${s.appId}`);
                if (list.waiting) return list.waiting;
                if (list.body.data.length !== 1) return `${list.body.data.length} coding sessions for App ${s.appId}`;
                s.codingSession = list.body.data[0].id;
                const calls = await get(`/${s.codingSession}/calls`);
                if (calls.waiting) return calls.waiting;
                s.calls = calls.body.data;
                seen.push(...s.calls.map((c) => `${c.turn_id} ${c.trace_span_id ? 'linked' : 'no trace'}`));
            }
            return seen;
        }, { timeout: TRACE_WAIT, intervals: [2_000] }).toEqual(sides.flatMap((s) => s.turns.map((t) => `${t} linked`)));
        return sides;
    } finally {
        vendor.close();
    }
}

// The tests of a gateway share its calls, as the wait for their traces is most of
// the time. A test that runs alone, or again, makes its own.
const shared = new Map<string, [Side, Side]>();
async function callsThrough(page: Page, gateway: string): Promise<[Side, Side]> {
    const sides = shared.get(gateway) ?? (await twoUsersOneSessionId(page, gateway));
    shared.set(gateway, sides);
    return sides;
}

test.afterAll(async ({ browser }) => {
    if (made.length === 0) return;
    const context = await browser.newContext();
    const page = await context.newPage();
    await login(page, config.admin_email);
    for (const path of made) await apiDeleteQuietly(page, `/api/v1${path}`);
    await context.close();
});

for (const gateway of gateways) {
    test.describe(`Links between coding sessions and agent traces: ${gateway.name}`, () => {
        test('a call opens in its trace and back, with two users on one session ID', async ({ page }) => {
            test.setTimeout(TEST_TIMEOUT);
            await login(page, config.admin_email);
            const sides = await callsThrough(page, gateway.url);
            expect(sides[0].codingSession).not.toBe(sides[1].codingSession);
            const traces = sides.map((s) => new Set(s.calls.map((c) => c.trace_session_id)));
            expect([...traces[0]].filter((id) => traces[1].has(id)), 'a trace with calls of both users').toEqual([]);
            const spans = sides.flatMap((s) => s.calls.map((c) => c.trace_span_id));
            expect(new Set(spans).size, 'a step for each call').toBe(4);

            // The first call of one user and the second of the other, so that a
            // link to a fixed step or call fails.
            for (const [i, s] of sides.entries()) {
                const call = s.calls[i];
                await page.goto(`${config.base_url}/admin/coding-sessions/${s.codingSession}`);
                const row = page.getByRole('table', { name: 'Calls' }).getByRole('row').filter({ hasText: call.turn_id });
                await row.getByRole('link', { name: 'Open trace' }).click();
                await expect(page).toHaveURL(`${config.base_url}/admin/agent-sessions/${call.trace_session_id}?span=${call.trace_span_id}`);

                const drawer = page.getByTestId('span-drawer');
                await expect(drawer).toContainText(call.trace_span_id!);
                await drawer.getByRole('link', { name: 'Open coding session' }).click();
                await expect(page).toHaveURL(`${config.base_url}/admin/coding-sessions/${s.codingSession}?call=${call.id}`);
                await expect(page.getByRole('dialog')).toBeVisible();
            }
        });

        test('only a user who may read both views gets the links', async ({ page, browser }) => {
            test.setTimeout(TEST_TIMEOUT);
            await login(page, config.admin_email);
            const [side] = await callsThrough(page, gateway.url);
            const call = side.calls[1];
            const run = randomUUID().slice(0, 8);
            const users = [
                { name: 'analytics only', permissions: ['analytics:read'], analytics: true, traces: false },
                { name: 'traces only', permissions: ['traces:read'], analytics: false, traces: true },
                { name: 'both', permissions: ['analytics:read', 'traces:read'], analytics: true, traces: true },
                { name: 'neither', permissions: ['llms:read'], analytics: false, traces: false },
            ];
            for (const u of users) {
                const role = await apiExpect(page, 'POST', '/api/v1/rbac/roles', 201, { name: `e2e links ${u.name} ${run}`, description: 'trace links e2e', permissions: u.permissions });
                const email = `links_${u.name.replace(' ', '_')}_${run}@tyk.io`;
                const user = await apiExpect(page, 'POST', '/api/v1/users', 201, resource('users', {
                    email, name: `Links ${u.name}`, password: config.password, email_verified: true, role_ids: [Number(role.data.id)],
                }));

                await test.step(u.name, async () => {
                    const context = await browser.newContext();
                    try {
                        const own = await context.newPage();
                        await login(own, email);
                        const both = u.analytics && u.traces;
                        const status = async (path: string) => (await apiCall(own, 'GET', `/api/v1${path}`)).status();
                        const calls = await apiCall(own, 'GET', `/api/v1/analytics/coding-sessions/${side.codingSession}/calls`);
                        expect(calls.status()).toBe(u.analytics ? 200 : 403);
                        expect(await status(`/agent-tracing/sessions/${call.trace_session_id}`)).toBe(u.traces ? 200 : 403);
                        for (const path of [
                            `/analytics/coding-sessions/${side.codingSession}/traces`,
                            `/agent-tracing/sessions/${call.trace_session_id}/coding-sessions`,
                            `/agent-tracing/spans/${call.trace_span_id}/coding-calls?app_id=${side.appId}`,
                        ]) {
                            expect(await status(path), path).toBe(both ? 200 : 403);
                        }
                        if (u.analytics) {
                            const text = await calls.text();
                            for (const field of ['trace_session_id', 'trace_span_id', 'trace_missing_reason']) {
                                // A linked call has no reason, so that field is never there.
                                expect(text.includes(`"${field}"`), field).toBe(both && field !== 'trace_missing_reason');
                            }
                            await own.goto(`${config.base_url}/admin/coding-sessions/${side.codingSession}`);
                            await expect(own.getByRole('table', { name: 'Calls' })).toContainText(call.turn_id);
                            await expect(own.getByText('Agent trace', { exact: true })).toHaveCount(both ? 1 : 0);
                            // One in the header and one for each call.
                            await expect(own.getByRole('link', { name: 'Open trace' })).toHaveCount(both ? 3 : 0);
                        }
                        if (u.traces) {
                            const lookups: string[] = [];
                            own.on('request', (q) => {
                                const name = new URL(q.url()).pathname.match(/^\/api\/v1\/.*\/(coding-sessions|coding-calls)$/)?.[1];
                                if (name) lookups.push(name);
                            });
                            await own.goto(`${config.base_url}/admin/agent-sessions/${call.trace_session_id}?span=${call.trace_span_id}`);
                            await expect(own.getByTestId('span-drawer')).toContainText(call.trace_span_id!);
                            await expect(own.getByRole('link', { name: 'Open coding session', includeHidden: true })).toHaveCount(both ? 2 : 0);
                            // Without the permission the page does not even ask.
                            if (both) expect(lookups).toEqual(expect.arrayContaining(['coding-sessions', 'coding-calls']));
                            else expect(lookups).toEqual([]);
                        }
                    } finally {
                        await context.close();
                        // Each one takes a licensed seat.
                        await apiDeleteQuietly(page, `/api/v1/users/${user.data.id}`);
                        await apiDeleteQuietly(page, `/api/v1/rbac/roles/${role.data.id}`);
                    }
                });
            }
        });
    });
}
