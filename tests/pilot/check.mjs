import { execFileSync } from "node:child_process";
import assert from "node:assert/strict";
import { connect, enroll } from "../../sdk/typescript/pilot.mts";
import { randomUUID } from "node:crypto";
process.loadEnvFile("deploy/compose/.env");
const env = process.env,
    base = "http://127.0.0.1:19090";
const author = env.PILOT_AUTHOR,
    reviewer = env.PILOT_REVIEWER,
    op = env.PILOT_OPERATOR;
async function api(token, path, body, expected = 200, headers = {}) {
    const r = await fetch(base + path, {
        method: body ? "POST" : "GET",
        headers: {
            Authorization: "Bearer " + token,
            "Content-Type": "application/json",
            ...headers,
        },
        body: body ? JSON.stringify(body) : undefined,
    });
    const data = await r.json();
    assert.equal(r.status, expected, [path, body?.Action, data.code].join(" "));
    return data;
}
const state = async () => (await api(author, "/admin/v1/state")).state;
async function cmd(actor, Action, ID = "", data = {}, status = 200) {
    return api(
        actor,
        "/admin/v1/commands",
        {
            Version: (await state()).Version,
            Reason: "pilot regression",
            Action,
            ID,
            ...data,
        },
        status,
    );
}
const name = "desk" + randomUUID().slice(0, 8);
const system = {
    Code: name,
    Name: "Service desk",
    Owner: "IT",
    Category: "ITSM",
    Environment: "test",
    Zone: env.EAC_TEST_ZONE ?? "desk",
};
if (env.EAC_TEST_ZONE) {
    await api(author, "/admin/v1/workers", null, 403);
    const workers = await api(op, "/admin/v1/workers");
    assert.equal(workers[env.EAC_TEST_ZONE].online, true);
    await cmd(
        author,
        "system",
        "",
        { System: { ...system, Zone: "unregistered" } },
        400,
    );
    await cmd(
        author,
        "system",
        "",
        { System: { ...system, Environment: "production" } },
        400,
    );
}
await cmd(author, "system", "", { System: system });
await api(reviewer, "/admin/v1/probe", { Account: "teamA" });
const releases = {};
for (const tool of ["create", "list"]) {
    const { id } = await cmd(author, "candidate", "", {
        Manifest: {
            System: name,
            Service: name,
            Tool: tool,
            Operation: tool,
            Description: "Ticket " + tool,
            Tag: "pilot",
        },
    });
    await cmd(author, "approve", id, {}, 403);
    const check = await api(author, "/admin/v1/validate", {
        ID: id,
        Input: tool === "list" ? { page: 0 } : { key: "test", title: "test" },
    });
    assert.equal(check.mode, "mock");
    await api(
        author,
        "/admin/v1/validate",
        { ID: id, Input: { project: "overwrite" } },
        400,
    );
    await cmd(reviewer, "approve", id);
    await cmd(op, "activate", id);
    releases[tool] = id;
}
console.log("PASS: system, probe, review and activation");
const grants = {},
    tokens = {};
for (const id of ["a", "b"]) {
    const ID = "pilot-" + id;
    if (!(await state()).Devices[ID]) {
        const { invitation } = await cmd(op, "invite", ID, {
            Device: {
                Agent: ID,
                App: "desk",
                Owner: "IT",
                Organization: "support",
                Platform: "test",
                Client: ID,
                Subject: "admin/" + ID,
            },
        });
        tokens[id] = await enroll(base, ID, invitation);
        await api(
            "",
            "/enroll",
            {
                Action: "start",
                ID,
                Invitation: invitation,
                PublicKey: "00".repeat(32),
            },
            403,
        );
    } else tokens[id] = (await cmd(op, "rotate", ID)).value;
    for (const tool of id === "a" ? ["list", "create"] : ["list"]) {
        const { id: sub } = await cmd(author, "subscribe", "", {
            Grant: {
                Instance: ID,
                Release: releases[tool],
                Account: id === "a" ? "teamA" : "teamB",
                Expires: Math.floor(Date.now() / 1000) + 3600,
                Action: "both",
            },
        });
        await cmd(reviewer, "grant", sub);
        grants[id + tool] = sub;
    }
}
console.log("PASS: enrollment/rotation and subscription");
const catalog = "/v1/catalog/" + name,
    create = "/v1/call/" + name + "/create";
async function jwt(resource) {
    const r = await fetch(
        "http://127.0.0.1:19000/api/login/oauth/access_token",
        {
            method: "POST",
            body: new URLSearchParams({
                client_id: "pilot-a",
                client_secret: env.PILOT_CLIENT_A,
                grant_type: "client_credentials",
                resource,
            }),
        },
    );
    const jwt = (await r.json()).access_token;
    assert.ok(jwt, "missing Casdoor access token");
    return jwt;
}
await api(await jwt("https://other.example/runtime"), catalog, null, 401);
assert.equal(
    (await api(await jwt("https://eac.example/runtime"), catalog)).length,
    2,
);
await api(tokens.a, "/admin/v1/state", null, 401);
assert.equal((await api(tokens.b, catalog)).length, 1);
await api(tokens.a, catalog, null, 403, { "X-Tenant": "other" });
const read = "/v1/call/" + name + "/list";
const delegate = {
    Grant: {
        Instance: "pilot-a",
        Release: releases.list,
        Account: "teamA",
        Expires: Math.floor(Date.now() / 1000) + 600,
        Action: "both",
    },
};
const { id: delegation } = await cmd(env.PILOT_USER, "delegate", "", delegate);
await cmd(reviewer, "grant", delegation);
await cmd(reviewer, "grant", delegation);
await api(tokens.a, read, {}, 200, { "X-Delegation": "user" });
await api(tokens.a, read, {}, 403, { "X-Delegation": "forged" });
await cmd(env.PILOT_USER, "withdraw", delegation);
await api(tokens.a, read, {}, 403, { "X-Delegation": "user" });
const initial = tokens.b;
tokens.b = (await cmd(op, "rotate", "pilot-b")).value;
await api(initial, catalog, null, 401);
await cmd(op, "block", "device/pilot-b");
await api(tokens.b, catalog, null, 401);
await cmd(op, "unblock", "device/pilot-b");
console.log(
    "PASS: contract mock, tenant isolation, delegation withdrawal, duplicate approval, rotation and freeze",
);
const input = { title: "Network support", key: randomUUID() };
await api(tokens.b, create, input, 403);
await api(tokens.a, create, { ...input, project: "forged" }, 400);
console.log(
    "PASS: real JWT, wrong audience, admin separation, out-of-scope denial",
);
const results = await Promise.all(
    Array.from({ length: 50 }, async () => {
        const r = await fetch(base + create, {
            method: "POST",
            headers: {
                Authorization: "Bearer " + tokens.a,
                "Content-Type": "application/json",
            },
            body: JSON.stringify(input),
        });
        assert.ok([200, 202].includes(r.status), "write HTTP " + r.status);
        return r.json();
    }),
);
assert.equal(new Set(results.map((x) => x.invocationId)).size, 1);
const result = await api(tokens.a, "/v1/status/" + results[0].invocationId);
assert.equal(result.status, "SUCCESS");
assert.ok(result.ticketId);
if (env.EAC_TEST_ZONE) {
    const events = await api(
        env.PILOT_AUDITOR,
        "/admin/v1/events?trace=" + result.invocationId,
    );
    assert.equal(
        events.filter(
            (row) =>
                row.action === "worker.claim" &&
                row.detail.zone === env.EAC_TEST_ZONE,
        ).length,
        1,
    );
    console.log("PASS mTLS remote write and zone-bound claim");
}
await api(tokens.b, "/v1/status/" + result.invocationId, null, 403);
await api(tokens.a, create, { ...input, title: "changed" }, 409);
console.log("PASS: 50 writes, one invocation, ticket", result.ticketId);
if (process.env.EAC_TEST_SDK === "1") {
    const options = {
        env: {
            ...process.env,
            SDK_SERVICE: name,
            SDK_TOKEN: tokens.a,
            SDK_KEY: input.key,
            SDK_ID: result.invocationId,
        },
        stdio: "inherit",
    };
    execFileSync("go", ["test", "-count=1", "./sdk/go"], options);
    execFileSync("python3", ["-B", "sdk/python/test_eac.py"], options);
}
const client = await connect(base, name, tokens.a);
try {
    assert.equal((await client.listTools()).tools.length, 2);
    const dup = await client.callTool({ name: "create", arguments: input });
    assert.equal(JSON.parse(dup.content[0].text).ticketId, result.ticketId);
    const list = await client.callTool({ name: "list", arguments: {} });
    assert.equal(
        JSON.parse(list.content[0].text).items.filter(
            (x) => x.ticketId === result.ticketId,
        ).length,
        1,
    );
    await cmd(op, "revoke", grants.acreate);
    assert.equal((await client.listTools()).tools.length, 1);
    assert.equal(
        (await client.callTool({ name: "create", arguments: input })).isError,
        true,
    );
} finally {
    await client.close();
}
await api(tokens.a, create, input, 403);
const revised = (
    await cmd(author, "candidate", "", {
        Manifest: {
            System: name,
            Service: name,
            Tool: "list",
            Operation: "list",
            Description: "revised list",
            Tag: "pilot",
        },
    })
).id;
await cmd(op, "activate", revised, {}, 403);
assert.equal((await api(tokens.a, catalog)).length, 1);
if (env.EAC_TEST_ENTERPRISE === "1") {
    const cohort = { Grant: { Instance: "pilot-a" } };
    await cmd(op, "canary", revised, cohort, 403);
    await cmd(reviewer, "approve", revised);
    await cmd(op, "canary", revised, cohort);
    assert.equal((await api(tokens.a, catalog)).length, 0);
    const { id } = await cmd(author, "subscribe", "", {
        Grant: {
            Instance: "pilot-a",
            Release: revised,
            Account: "teamA",
            Action: "both",
            Expires: Math.floor(Date.now() / 1000) + 300,
        },
    });
    await cmd(reviewer, "grant", id);
    const revision = async (token) =>
        (await api(token, catalog))[0]._meta["eac/revision"];
    assert.equal(await revision(tokens.a), revised);
    assert.equal(await revision(tokens.b), releases.list);
    for (const protocolVersion of ["2025-03-26", "2025-06-18", "2025-11-25"]) {
        const rpc = (method, params) =>
            api(tokens.a, "/mcp/" + name, {
                id: 1,
                jsonrpc: "2.0",
                method,
                params,
            });
        assert.equal(
            (await rpc("initialize", { protocolVersion })).result
                .protocolVersion,
            protocolVersion,
        );
        assert.equal(
            (await rpc("tools/list", {})).result.tools[0]._meta["eac/revision"],
            revised,
        );
        assert.equal(
            (await rpc("tools/call", { name: "list", arguments: {} })).result
                .isError,
            false,
        );
    }
    await cmd(op, "block", "service/" + name);
    await api(tokens.a, read, {}, 403);
    await api(tokens.b, read, {}, 403);
    await cmd(op, "unblock", "service/" + name);
    await cmd(op, "canary", releases.list, cohort);
    assert.equal(await revision(tokens.a), releases.list);
    await cmd(op, "revoke", id);
    console.log("PASS canary isolation, MCP negotiation, stop and rollback");
} else await cmd(reviewer, "approve", revised);
await cmd(op, "activate", revised);
assert.equal((await api(tokens.a, catalog)).length, 0);
await cmd(op, "activate", releases.list);
await cmd(op, "activate", releases.create);
await api(tokens.a, create, input, 403);
await cmd(op, "block", "tool/" + name + "/list");
await api(tokens.a, read, {}, 403);
await cmd(op, "unblock", "tool/" + name + "/list");
await cmd(op, "block", "service/" + name);
await api(tokens.a, read, {}, 403);
await cmd(op, "unblock", "service/" + name);
assert.equal((await api(tokens.a, catalog)).length, 1);
console.log(
    "PASS: candidate isolation, grant pinning, rollback, service and tool switches",
);
if (env.EAC_TEST_JAVA === "1") {
    const response = execFileSync("java", ["sdk/java/Catalog.java", name], {
        encoding: "utf8",
        env: { PATH: env.PATH, EAC_TOKEN: tokens.a },
    });
    assert.equal(JSON.parse(response).length, 1);
    console.log("PASS: Java 21 catalog");
}
await cmd(op, "block", "system/" + name);
assert.equal((await api(tokens.a, catalog)).length, 0);
await api(author, "/admin/v1/events", null, 403);
const events = await api(env.PILOT_AUDITOR, "/admin/v1/events");
assert.ok(
    events.some(
        (x) => x.target === result.invocationId && x.action === "result",
    ),
);
assert.ok(!JSON.stringify(events).includes(tokens.a));
console.log(
    "PASS: official MCP SDK, cross-protocol replay, revocation, audit, emergency stop",
);
