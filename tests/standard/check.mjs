import assert from "node:assert/strict";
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
    assert.ok(
        [expected].flat().includes(r.status),
        [path, body?.Action, data.code].join(" "),
    );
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
import { generateKeyPairSync, sign, createHash } from "node:crypto";
const name = "std" + randomUUID().slice(0, 10);
const { privateKey, publicKey } = generateKeyPairSync("ed25519");
const jwk = publicKey.export({ format: "jwk" });
const { invitation } = await cmd(op, "invite", name, {
    Device: {
        Agent: name,
        Platform: "local",
        Organization: "support",
        Owner: "it",
        App: "standard",
        RequireProof: true,
    },
});
const nonce = (
    await api("", "/enroll", {
        Action: "start",
        ID: name,
        Invitation: invitation,
        PublicKey: Buffer.from(jwk.x, "base64url").toString("hex"),
    })
).value;
const key = (
    await api("", "/enroll", {
        Action: "finish",
        ID: name,
        Proof: sign(null, Buffer.from(nonce), privateKey).toString("hex"),
    })
).value;
const encode = (x) => Buffer.from(JSON.stringify(x)).toString("base64url");
function headers(path, method) {
    const msg =
        encode({ typ: "dpop+jwt", alg: "EdDSA", jwk }) +
        "." +
        encode({
            jti: randomUUID(),
            iat: Math.floor(Date.now() / 1000),
            htm: method,
            htu: base + path,
            ath: createHash("sha256").update(key).digest("base64url"),
        });
    return {
        Authorization: "DPoP " + key,
        DPoP:
            msg +
            "." +
            sign(null, Buffer.from(msg), privateKey).toString("base64url"),
    };
}
function machine(path, body, status = 200, extra = {}) {
    return api(key, path, body, status, {
        ...headers(path, body ? "POST" : "GET"),
        ...extra,
    });
}
const catalog = "/v1/catalog/" + name;
const proof = headers(catalog, "GET");
await api(key, catalog, null, 401);
await api(key, catalog, null, 200, proof);
await api(key, catalog, null, 401, proof);
console.log("PASS DPoP signature, replay and downgrade");
const rule = {
    Environment: "test",
    MaxRisk: "R2",
    DeniedTools: [name + "/disabled"],
};
const { id: policy } = await cmd(author, "policyDraft", "", { Policy: rule });
await cmd(op, "policyActivate", policy, {}, 403);
await cmd(reviewer, "policyApprove", policy);
await cmd(op, "policyActivate", policy);
await cmd(author, "system", "", {
    System: {
        Code: name,
        Name: name,
        Owner: "it",
        Category: "ITSM",
        Environment: "test",
        Zone: env.EAC_TEST_ZONE ?? "desk",
    },
});
const profile = {
    openapi: "3.0.3",
    paths: {
        "/tickets": {
            get: {
                operationId: "readDraft",
                responses: { 200: { description: "ok" } },
            },
        },
    },
};
const upload = async (document, status) =>
    api(
        author,
        "/admin/v1/imports",
        {
            Document: document,
            System: name,
            Service: name,
            OperationID: "readDraft",
            Version: (await state()).Version,
        },
        status,
    );
for (const blocked of [
    { $ref: "https://invalid" },
    { "x-key": "secret" },
    { items: {} },
    { example: "private" },
])
    await upload({ ...profile, ...blocked }, 400);
const draft = await upload(profile, 201);
assert.equal((await state()).Releases[draft.id].Status, "pending");
await api(
    author,
    "/admin/v1/sandbox",
    { Profile: "sandbox", Operation: "list", Endpoint: "https://other" },
    400,
);
assert.equal(
    (
        await api(author, "/admin/v1/sandbox", {
            Profile: "sandbox",
            Operation: "list",
            Input: {},
        })
    ).outbound,
    false,
);
console.log(
    "PASS OpenAPI draft isolation, sensitive field rejection and sandbox",
);
const grants = {};
for (const tool of ["submit", "list"]) {
    const { id } = await cmd(author, "candidate", "", {
        Manifest: {
            System: name,
            Service: name,
            Tool: tool,
            Operation: tool,
            Description: "standard " + tool,
        },
    });
    await cmd(reviewer, "approve", id);
    await cmd(op, "activate", id);
    const { id: g } = await cmd(author, "subscribe", "", {
        Grant: {
            Instance: name,
            Release: id,
            Account: "teamA",
            Action: "both",
            Expires: Math.floor(Date.now() / 1000) + 900,
        },
    });
    await cmd(reviewer, "grant", g);
    grants[tool] = g;
}
assert.equal(
    (
        await api(reviewer, "/admin/v1/preview", {
            ID: name + "/submit",
            Grant: { Instance: name, Action: "invoke" },
        })
    ).reason,
    "PROOF_AND_APPROVAL_REQUIRED",
);
const call = "/v1/call/" + name + "/";
async function submit(extra = {}) {
    const body = { title: "Controlled change", key: randomUUID() };
    const x = await machine(call + "submit", body, 202, extra);
    assert.equal(x.status, "PENDING_APPROVAL");
    await machine(call + "submit", { ...body, title: "changed" }, 409, extra);
    const job = (await api(reviewer, "/admin/v1/jobs")).find(
        (j) => j.id === x.invocationId,
    );
    assert.equal(job.title, body.title);
    assert.equal(job.delegate, extra["X-Delegation"] ?? "");
    return {
        ID: job.id,
        Digest: job.digest,
        Action: "approve",
        Reason: "approved test",
    };
}
const decide = "/admin/v1/decisions";
async function wait(id, status) {
    for (let i = 0; i < 45; i++) {
        const response = await machine("/v1/status/" + id, null, [200, 202]);
        if (response.status === status) return response;
        await new Promise((r) => setTimeout(r, 400));
    }
    throw Error("job timeout " + status);
}
if (env.EAC_TEST_MOBILE === "1") {
    const mobile = await import("./mobile.mjs");
    const job = await submit();
    await mobile.approve(job.ID);
    assert.equal((await wait(job.ID, "SUCCESS")).status, "SUCCESS");
    console.log("PASS mobile offline denial and online approval");
}
const cancelled = await submit();
await api(author, decide, cancelled, 403);
await api(reviewer, decide, { ...cancelled, Digest: "wrong" }, 403);
await api(op, decide, { ...cancelled, Action: "cancel" });
await wait(cancelled.ID, "CANCELLED");
if (env.EAC_TEST_OUTAGE === "1" && env.EAC_TEST_ZONE === "branch") {
    const { execFileSync } = await import("node:child_process");
    function worker(action) {
        execFileSync("docker", [
            "compose",
            "-f",
            "deploy/compose/compose.yaml",
            "-f",
            "deploy/compose/pilot.yaml",
            "-f",
            "deploy/compose/enterprise.yaml",
            action,
            "worker",
        ]);
    }
    async function health(expected) {
        for (let i = 0; i < 40; i++) {
            if ((await api(op, "/admin/v1/workers")).branch.online === expected)
                return;
            await new Promise((resolve) => setTimeout(resolve, 250));
        }
        throw Error("unexpected worker health");
    }
    await health(true);
    const queued = await submit();
    worker("stop");
    try {
        await health(false);
        await machine(call + "list", {}, 503);
        await api(reviewer, decide, queued);
        await new Promise((resolve) => setTimeout(resolve, 3100));
        assert.equal(
            (await machine("/v1/status/" + queued.ID, null, 202)).status,
            "QUEUED",
        );
    } finally {
        worker("start");
    }
    await health(true);
    assert.ok((await wait(queued.ID, "SUCCESS")).ticketId);
    const trace = await api(
        env.PILOT_AUDITOR,
        "/admin/v1/events?trace=" + queued.ID,
    );
    assert.equal(trace.filter((x) => x.action === "worker.claim").length, 1);
    console.log(
        "PASS disconnected queue, no local fallback, one claim on recovery",
    );
}
const accepted = await submit();
await api(reviewer, decide, accepted);
await api(reviewer, decide, accepted);
assert.ok((await wait(accepted.ID, "SUCCESS")).ticketId);
async function rpc(method, params = {}) {
    const reply = await machine("/mcp/" + name, {
        id: 1,
        jsonrpc: "2.0",
        method,
        params,
    });
    return reply;
}
const { uri } = (await rpc("resources/list")).result.resources[0];
assert.ok((await rpc("resources/read", { uri })).result.contents.length);
assert.ok((await rpc("resources/read", { uri: "file:///untrusted" })).error);
assert.ok((await rpc("prompts/get", { name: "list" })).result.messages.length);
const read = await machine(call + "list", {}, 202, { Prefer: "respond-async" });
const result = await wait(read.invocationId, "SUCCESS");
assert.ok((await machine(result.resultRef)).length);
await cmd(op, "revoke", grants.list);
await machine(result.resultRef, null, 403);
assert.ok((await rpc("resources/read", { uri })).error);
assert.ok((await rpc("prompts/get", { name: "list" })).error);
const audit = "/admin/v1/events?limit=10&export=1&trace=" + accepted.ID;
await api(author, audit, null, 403);
assert.ok((await api(env.PILOT_AUDITOR, audit)).length);
assert.ok(Object.hasOwn(await api(op, "/admin/v1/alerts"), "unknown"));
console.log("PASS MCP resources, prompts, audit filtering and alerts");
async function delegate(expires) {
    const { id } = await cmd(env.PILOT_USER, "delegate", "", {
        Grant: {
            Instance: name,
            Release: (await state()).Active[name + "/submit"],
            Account: "teamA",
            Action: "both",
            Expires: expires,
        },
    });
    await cmd(reviewer, "grant", id);
    return id;
}
const asUser = { "X-Delegation": "user" };
if (env.EAC_TEST_MOBILE === "1") {
    const mobile = await import("./mobile.mjs");
    const expires = Math.floor(Date.now() / 1000) + 12;
    await delegate(expires);
    const stale = await submit(asUser);
    await mobile.approve(stale.ID, expires * 1000);
    await api(reviewer, decide, stale, 409);
    await jobStatus(stale.ID, "EXPIRED");
    console.log("PASS expiry while offline and stale decision rejection");
}
const delegation = await delegate(Math.floor(Date.now() / 1000) + 600);
const delegated = await submit(asUser);
await api(reviewer, decide, delegated);
async function jobStatus(id, status) {
    for (let i = 0; i < 45; i++) {
        const job = (await api(op, "/admin/v1/jobs")).find((j) => j.id === id);
        if (job?.status === status) return job;
        await new Promise((r) => setTimeout(r, 400));
    }
    throw Error("missing expected status " + status);
}
assert.ok((await jobStatus(delegated.ID, "SUCCESS")).receipt);
const withdrawn = await submit(asUser);
await api(reviewer, decide, withdrawn);
await cmd(env.PILOT_USER, "withdraw", delegation);
await jobStatus(withdrawn.ID, "DENIED");
console.log("PASS delegated approval and withdrawal before dispatch");
const blocked = await submit();
await api(reviewer, decide, blocked);
await cmd(op, "revoke", grants.submit);
await jobStatus(blocked.ID, "DENIED");
console.log(
    "PASS approval binding, cancellation, idempotence, post-approval revocation, encrypted result reauthorization",
);

if (env.EAC_TEST_MOBILE === "1") {
    const mobile = await import("./mobile.mjs");
    await mobile.freeze(name);
    await machine(catalog, null, 401);
    console.log("PASS mobile emergency disable and credential rejection");
}
