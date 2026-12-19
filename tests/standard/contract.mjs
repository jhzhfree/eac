// Isolated console check against built assets with a mocked control plane.
import { chromium } from "playwright";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
const read = (path) => readFileSync(new URL("../../" + path, import.meta.url));
const rest = JSON.parse(read("examples/assets/connectors.json"));
const doc = read("examples/assets/openapi.json");
const state = {
    documents: { registry: "assets" },
    rest,
    actor: { ID: "author", Role: "author" },
    connector: { Zone: "local" },
    portal: {},
    metrics: {},
    accounts: {},
    state: {
        Version: 7,
        Systems: { assets: { Code: "assets" } },
        Devices: {},
        Releases: {},
        Grants: {},
        Blocked: {},
        Active: {},
    },
};
const browser = await chromium.launch({
    executablePath: process.env.CHROMIUM_PATH,
});
try {
    const page = await browser.newPage({
        viewport: { width: 390, height: 844 },
    });
    page.setDefaultTimeout(5000);
    let silenced = false;
    let retried = false;
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    const commands = [];
    let unread = true;
    let held = false;
    let confirmed = false;
    await page.route("**/*", (route) => {
        const req = route.request(),
            path = new URL(req.url()).pathname;
        if (path.startsWith("/admin/")) {
            if (path.endsWith("/jobs"))
                return route.fulfill({
                    json: [
                        {
                            id: "inv-mcp",
                            tool: "inventory/adjust",
                            instance: "agent",
                            risk: "R2",
                            receiptAttempts: 2,
                            receiptNext: null,
                            receipt: confirmed ? 72 : 0,
                            status: confirmed ? "SUCCESS" : "UNKNOWN",
                            digest: "hash",
                            expires: new Date().toISOString(),
                        },
                    ],
                });
            if (path.endsWith("/decisions")) {
                const q = req.postDataJSON();
                assert.equal(q.ID, "inv-mcp");
                assert.equal(q.Action, "reconcile");
                assert.equal(q.Digest, "hash");
                confirmed = true;
                return route.fulfill({ json: { status: "SUCCESS" } });
            }
            if (path.endsWith("/federations")) {
                assert.deepEqual(req.postDataJSON(), { source: "adjust" });
                return route.fulfill({
                    json: {
                        system: "assets",
                        operation: "submit",
                        pin: "a".repeat(64),
                    },
                });
            }
            if (path.endsWith("/sandbox")) {
                assert.deepEqual(req.postDataJSON(), {
                    Profile: "sandbox",
                    Revision: "stock",
                    Input: { code: "FA" },
                    Response: { assets: [] },
                });
                return route.fulfill({
                    json: {
                        revision: "stock",
                        responseChecked: true,
                        outbound: false,
                        records: [],
                    },
                });
            }
            if (path.endsWith("/silences")) {
                if (req.method() === "POST") {
                    const change = req.postDataJSON();
                    assert.equal(change.reason, "fixed");
                    silenced = !change.id;
                    if (silenced) assert.equal(change.minutes, 30);
                }
                return route.fulfill({
                    json: {
                        reachable: 3,
                        total: 3,
                        synced: true,
                        items: silenced
                            ? [
                                  {
                                      id: "case",
                                      copies: 3,
                                      divergent: false,
                                      alert: "EACLeaseUnhealthy",
                                      endsAt: new Date().toISOString(),
                                      reason: "fixed",
                                  },
                              ]
                            : [],
                    },
                });
            }
            if (path.endsWith("/review-impact")) {
                const q = req.postDataJSON();
                if (q.targets)
                    assert.deepEqual(q.targets, {
                        followup: "new",
                        second: "gray",
                    });
                return route.fulfill({
                    json: {
                        version: q.Version,
                        decision: {
                            policy: "policy-test",
                            voteMinutes: 15,
                            selection: "selection-test",
                            risk: "high",
                            stage: "first",
                            required: 2,
                        },
                        instances: 2,
                        accounts: 1,
                        localApprovalAllowed: true,
                        pairs: ["new", "gray"].map((target) => ({
                            target,
                            risk: "high",
                            system: "assets",
                            tool: "inventory/lookup",
                            selected: 1,
                            writes: 0,
                            canary: target === "gray" ? 1 : 0,
                            diff: {
                                base: "old",
                                reason: "candidate",
                                risk: "breaking",
                                impact: {},
                                changes: [],
                                total: 0,
                            },
                        })),
                    },
                });
            }
            if (path.endsWith("/lease-health"))
                return route.fulfill({
                    json: [
                        {
                            scope: "west",
                            zone: "local",
                            inventoryEnabled: true,
                            stale: false,
                            compensated: 7,
                            overdue: 1,
                            outstanding: 4,
                            oldestSeconds: 31,
                            consecutiveFailures: 0,
                        },
                    ],
                });
            if (
                path.includes("/deliveries") &&
                req.url().includes("status=sent")
            )
                return route.fulfill({
                    json: {
                        items: [
                            {
                                notice: "alert",
                                system: "assets",
                                sent: new Date().toISOString(),
                                tool: "lookup",
                                confirmation: "duplicate",
                                receiptHash: "test-digest",
                                channel: "hook",
                            },
                        ],
                    },
                });
            if (path.endsWith("/deliveries/resolve-batch")) {
                const b = req.postDataJSON();
                assert.equal(b.action, held ? "recheck" : "hold");
                assert.deepEqual(b.items, [
                    { notice: "issue", channel: "hook", version: held ? 2 : 1 },
                ]);
                held = !held;
                return route.fulfill({ json: {} });
            }
            if (path.endsWith("/deliveries/resolve")) {
                const action = req.postDataJSON();
                assert.equal(action.version, held ? 2 : 1);
                assert.equal(action.reason, "fixed");
                assert.equal(action.action, held ? "recheck" : "hold");
                held = !held;
                return route.fulfill({ json: {} });
            }
            if (req.url().includes("status=anomalies"))
                return route.fulfill({
                    json: {
                        items: [
                            {
                                notice: "issue",
                                system: "assets",
                                channel: "hook",
                                tool: "lookup",
                                idle: true,
                                version: held ? 2 : 1,
                                receiptState: held ? "held" : "mismatch",
                            },
                        ],
                    },
                });
            if (path.includes("/deliveries")) {
                if (req.method() === "POST") {
                    assert.deepEqual(req.postDataJSON(), {
                        notice: "alert",
                        channel: "hook",
                        reason: "fixed",
                        generation: 2,
                    });
                    retried = true;
                }
                return route.fulfill({
                    json: {
                        items: retried
                            ? []
                            : [
                                  {
                                      notice: "alert",
                                      channel: "hook",
                                      generation: 2,
                                      system: "assets",
                                      tool: "lookup",
                                      revision: "new",
                                      due: new Date().toISOString(),
                                  },
                              ],
                    },
                });
            }
            if (path.endsWith("/notifications")) {
                if (req.method() === "POST") {
                    assert.equal(req.postDataJSON().id, "notice");
                    unread = false;
                }
                return route.fulfill({
                    json: {
                        unread: unread ? 1 : 0,
                        items: [
                            {
                                id: "notice",
                                kind: "activate",
                                system: "assets",
                                tool: "inventory/lookup",
                                risk: "breaking",
                                previous: "old",
                                revision: "new",
                                at: new Date().toISOString(),
                                unread,
                            },
                        ],
                    },
                });
            }
            if (path.endsWith("/imports/operations"))
                return route.fulfill({
                    json: {
                        operations: req
                            .postDataJSON()
                            .Document?.includes("maintain")
                            ? ["maintain"]
                            : ["lookup", "enable"],
                    },
                });
            if (req.method() === "POST") commands.push(req.postDataJSON());
            return route.fulfill({ json: path.endsWith("state") ? state : {} });
        }
        if (path !== "/" && !/^\/assets\/[\w-]+\.(js|css)$/.test(path))
            return route.abort();
        return route.fulfill({
            body: read(
                "web/apps/console/dist" + (path === "/" ? "/index.html" : path),
            ),
            contentType:
                path === "/"
                    ? "text/html"
                    : path.endsWith(".js")
                      ? "application/javascript"
                      : "text/css",
        });
    });
    await page.goto("https://console.invalid/");
    const click = (name) =>
        page.getByRole("button", { name, exact: true }).click();
    await click("English");
    await click("Releases");
    const form = page.locator("#candidate");
    await form.locator("select").first().selectOption("assets");
    await form.locator(".mapping select").selectOption("PATCH /assets/{code}");
    for (const [name, value] of [
        ["Service", "inventory"],
        ["Tool", "update"],
        ["Tool description", "Update asset"],
    ])
        await form.getByPlaceholder(name, { exact: true }).fill(value);
    const box = form.locator("textarea");
    const spec = JSON.parse(await box.inputValue());
    assert.equal(spec.inputs.code.in, "path");
    spec.inputs.active = {
        type: "boolean",
        target: "enabled",
        in: "body",
        required: true,
    };
    await box.fill(JSON.stringify(spec));
    await Promise.all([
        page.waitForResponse("**/admin/v1/state*"),
        click("Submit for review"),
    ]);
    assert.equal(commands[0].Manifest.Operation, "create");
    assert.deepEqual(commands[0].Manifest.contract, spec);
    assert.ok(
        await page.evaluate(
            () => document.documentElement.scrollWidth <= innerWidth + 1,
        ),
    );
    await click("Standard tools");
    await page.locator("input[type=file]:not([multiple])").setInputFiles({
        name: "asset.json",
        mimeType: "application/json",
        buffer: doc,
    });
    await page
        .locator("select")
        .filter({ hasText: "lookup" })
        .selectOption("enable");
    await Promise.all([
        page.waitForResponse("**/admin/v1/state*"),
        click("Stage import"),
    ]);
    assert.equal(commands[1].OperationID, "enable");
    assert.equal(commands[1].Document, doc.toString());
    const upload = async (name, multiple) =>
        page
            .locator(
                multiple
                    ? "input[type=file][multiple]"
                    : "input[type=file]:not([multiple])",
            )
            .setInputFiles({
                name,
                mimeType: "application/yaml",
                buffer: read("examples/assets/" + name),
            });
    await page.locator('input[placeholder="operationId"]').waitFor();
    await upload("combined.yaml", false);
    await page.locator("select").filter({ hasText: "maintain" }).waitFor();
    await upload("models.yaml", true);
    await Promise.all([
        page.waitForResponse("**/admin/v1/imports"),
        click("Stage import"),
    ]);
    assert.equal(commands.at(-1).OperationID, "maintain");
    assert.match(commands.at(-1).References["models.yaml"], /allOf/);
    await page.locator('input[placeholder="operationId"]').waitFor();
    await page.getByLabel("Approved source").selectOption("registry");
    await page
        .locator("select")
        .filter({ hasText: "lookup" })
        .selectOption("lookup");
    await Promise.all([
        page.waitForResponse("**/admin/v1/state*"),
        click("Stage import"),
    ]);
    assert.equal(commands.at(-1).Remote, "registry");
    assert.equal(commands.at(-1).System, "assets");
    assert.equal(commands.at(-1).Document, undefined);
    state.rest = JSON.parse(read("examples/assets/branch.json"));
    state.accounts = {
        east: {
            auth: "apiKey",
            system: "assets",
            project: "branch",
            write: true,
        },
    };
    await page.reload();
    await click("Releases");
    await form.locator("select").first().selectOption("assets");
    await form.locator(".mapping select").selectOption("PATCH /assets/{code}");
    for (const [name, value] of [
        ["Service", "inventory"],
        ["Tool", "update"],
        ["Tool description", "Update asset"],
    ])
        await form.getByPlaceholder(name, { exact: true }).fill(value);
    await Promise.all([
        page.waitForResponse("**/admin/v1/state*"),
        click("Submit for review"),
    ]);
    assert.equal(commands.at(-1).Manifest.Operation, "submit");
    await form.getByLabel("Upstream alias (optional)").fill("adjust");
    await click("Inspect upstream contract");
    await form.getByText("R2 Approval required").waitFor();
    await Promise.all([
        page.waitForResponse("**/admin/v1/commands"),
        click("Submit for review"),
    ]);
    assert.equal(commands.at(-1).Manifest.Operation, "submit");
    assert.equal(commands.at(-1).Manifest.source, "adjust");
    assert.equal(commands.at(-1).Manifest.pin, "a".repeat(64));
    assert.equal(commands.at(-1).Manifest.contract, undefined);
    state.state.Releases.old = {
        ID: "old",
        System: "assets",
        Service: "inventory",
        Tool: "lookup",
        Status: "quarantined",
        remote: "registry",
        Operation: "list",
    };
    state.state.Active["inventory/lookup"] = "old";
    state.reviews = {
        old: {
            analysis: {
                reason: "contractChanged",
                risk: "breaking",
                base: "old",
                at: new Date().toISOString(),
                total: 1,
                impact: {
                    active: true,
                    canary: 2,
                    instances: 3,
                    accounts: 1,
                    grants: 4,
                    pending: 2,
                    openCalls: 5,
                },
                changes: [
                    {
                        path: "/outputs/label",
                        kind: "removed",
                        risk: "breaking",
                        before: "string",
                    },
                ],
            },
        },
    };
    await page.reload();
    await click("Releases");
    await page.getByText("Contract impact · Potentially breaking").waitFor();
    await page.getByText("Open calls at isolation 5").waitFor();
    await page.getByText("Field changes · 1 / 1").click();
    await page.getByText("/outputs/label", { exact: true }).waitFor();
    state.state.Releases.stock = {
        ID: "stock",
        System: "assets",
        Service: "inventory",
        Tool: "stock",
        Operation: "list",
        Status: "pending",
        source: "stock",
        mcp: {
            type: "object",
            properties: { code: { type: "string" } },
            required: ["code"],
        },
    };
    state.reviews.stock = {};
    await page.reload();
    await click("Releases");
    await page
        .getByText("Review contract, target and revision diff")
        .last()
        .click();
    await page.getByLabel("Mock arguments").last().fill('{"code":"FA"}');
    await page
        .getByLabel("Mock response JSON (optional)")
        .last()
        .fill('{"assets":[]}');
    await click("Run sandbox");
    await page.getByText("Input and mock response validated offline").waitFor();
    delete state.state.Releases.stock;
    delete state.reviews.stock;
    const rules = {
        minimum: "low",
        canary: "medium",
        remote: "medium",
        additive: "low",
        dualFrom: "high",
        systems: {},
        voteMinutes: 30,
    };
    state.reviewPolicy = { active: { id: "base", rules } };
    await page.reload();
    await page.getByText("Review policy management").click();
    await page.getByLabel("First vote validity (minutes)").fill("11");
    await page.getByLabel("Policy change reason").fill("INC-23");
    await Promise.all([
        page.waitForResponse("**/admin/v1/commands"),
        click("Submit review policy"),
    ]);
    assert.equal(commands.at(-1).reviewRules.voteMinutes, 11);
    assert.equal(commands.at(-1).ID, "base");
    state.reviewPolicy.pending = {
        id: "revision",
        rules: { ...rules, voteMinutes: 11 },
        author: "author",
        reviewer: "reviewer",
    };
    state.actor = { ID: "operator", Role: "operator" };
    state.silenceManager = true;
    state.leaseMonitor = true;
    await page.reload();
    await page.getByText("Lease reconciliation · local / west").waitFor();

    page.on("dialog", (d) =>
        d.accept(d.type() === "prompt" ? "fixed" : undefined),
    );
    await click("Approvals & jobs");
    await page.getByText(/Federated receipt attempts 2/).waitFor();
    await page.getByText(/Automatic checks paused/).waitFor();
    await click("Reconcile");
    await page.getByText(/Receipt 72/).waitFor();
    await page.reload();
    await page.getByText("Review policy management").click();
    await page.getByLabel("Policy change reason").fill("INC-23");
    await Promise.all([
        page.waitForResponse("**/admin/v1/commands"),
        click("Activate review policy"),
    ]);
    assert.equal(commands.at(-1).Action, "reviewPolicyActivate");
    assert.equal(commands.at(-1).ID, "revision");
    delete state.reviewPolicy;
    await page.getByText("Contract notifications · Unread 1").click();
    await page.getByText("Alert silences").click();
    await page.getByText(/Silences synchronized/).waitFor();
    await click("Create silence");
    await page.getByText("Silence copies 3/3").waitFor();
    await click("Expire silence");
    await page
        .getByRole("button", { name: "Expire silence" })
        .waitFor({ state: "detached" });
    assert.equal(silenced, false);
    state.silenceManager = false;
    state.leaseMonitor = false;
    await click("Redeliver");
    await page.getByText("Redelivery queued").waitFor();
    assert.ok(retried);
    await click("Delivery receipts");
    await page.getByText("test-digest").waitFor();
    await click("Receipt anomalies");
    await page.getByText("Receipt mismatch").waitFor();
    await click("Hold receipt");
    await page.getByText("Receipt held").waitFor();
    await click("Recheck receipt");
    await page.getByText("Receipt mismatch").waitFor();
    await page.getByLabel("Select receipt").check();
    await click("Hold selected (1)");
    await page.getByText("Receipt held").waitFor();
    await page.getByLabel("Select receipt").check();
    await click("Recheck selected (1)");
    await page.getByText("Receipt mismatch").waitFor();
    await click("Hide receipts");
    await Promise.all([
        page.waitForResponse("**/admin/v1/commands"),
        click("Disable"),
    ]);
    assert.equal(commands.at(-1).Action, "block");
    assert.equal(commands.at(-1).ID, "account/assets/east");
    await click("Rotate");
    await page.locator("#account-version").fill("a".repeat(64));
    await Promise.all([
        page.waitForResponse("**/admin/v1/commands"),
        click("Submit account for review"),
    ]);
    assert.equal(commands.at(-1).Action, "accountStage");
    assert.equal(commands.at(-1).Binding.name, "east");
    await click("Rotate");
    await page.locator("#account-version").fill("bao:2");
    await page
        .getByLabel("Automatically switch after a successful probe")
        .check();
    await Promise.all([
        page.waitForResponse("**/admin/v1/commands"),
        click("Submit account for review"),
    ]);
    assert.equal(commands.at(-1).Binding.autoRotate, true);
    state.actor = { ID: "reviewer", Role: "reviewer" };
    state.state.pendingAccounts = {
        "account/assets/east": {
            binding: commands.at(-1).Binding,
            author: "operator",
            connector: "v1",
            expires: Math.floor(Date.now() / 1000) + 600,
        },
    };
    await page.reload();
    await Promise.all([
        page.waitForResponse("**/admin/v1/commands"),
        click("Probe and approve"),
    ]);
    assert.equal(commands.at(-1).Action, "accountApprove");
    state.state.Releases.new = {
        ...state.state.Releases.old,
        ID: "new",
        Status: "approved",
        Author: "publisher",
    };
    state.state.Grants = {
        previous: { Release: "old", Status: "superseded" },
        followup: {
            Instance: "agent",
            Account: "east",
            Release: "new",
            Action: "both",
            Author: "applicant",
            Status: "pending",
            reviewOf: "previous",
            Expires: Math.floor(Date.now() / 1000) + 600,
        },
    };
    await page.reload();
    await page.getByText("Contract notifications · Unread 1").click();
    await click("Mark as read");
    await page.getByText("Contract notifications · Unread 0").waitFor();
    await click("View subscriptions");
    await Promise.all([
        page.waitForResponse("**/admin/v1/commands"),
        click("Approve subscription for new revision"),
    ]);
    assert.equal(commands.at(-1).Action, "reapprove");
    assert.equal(commands.at(-1).riskAccepted, true);
    assert.equal(commands.at(-1).reviewSelection, "selection-test");
    assert.equal(commands.at(-1).ID, "followup");
    assert.equal(commands.at(-1).Grant.Release, "new");
    state.state.Grants.second = {
        ...state.state.Grants.followup,
        Instance: "branch",
    };
    await page.reload();
    await click("Subscriptions");
    await page.getByLabel("Select reapproval · agent").check();
    await page.getByLabel("Select reapproval · branch").check();
    await Promise.all([
        page.waitForResponse("**/admin/v1/commands"),
        click("Approve selection"),
    ]);
    assert.equal(commands.at(-1).Action, "batchReapprove");
    assert.equal(commands.at(-1).ID, "new");
    assert.deepEqual(commands.at(-1).ids, ["followup", "second"]);
    state.state.Releases.gray = { ...state.state.Releases.new, ID: "gray" };
    state.state.Grants.second.Release = "gray";
    await page.reload();
    await click("Subscriptions");
    await page.getByLabel("Select reapproval · agent").check();
    await page.getByLabel("Select reapproval · branch").check();
    await click("Preview review impact");
    await page
        .getByText("High risk · First approval requires a second reviewer")
        .waitFor();
    await page.getByText("Linked instances 2 · Linked accounts 1").waitFor();
    await page.getByText(/Canary instances 1 · Write permissions 0/).click();
    await page
        .getByText("Contract impact · Potentially breaking")
        .last()
        .waitFor();
    await page.getByLabel("Select reapproval · branch").uncheck();
    assert.equal(
        await page.getByText("Linked instances 2 · Linked accounts 1").count(),
        0,
    );
    await page.getByLabel("Select reapproval · branch").check();

    await Promise.all([
        page.waitForResponse("**/admin/v1/commands"),
        click("Approve selection"),
    ]);
    assert.equal(commands.at(-1).ID, "");
    assert.deepEqual(commands.at(-1).targets, {
        followup: "new",
        second: "gray",
    });
    assert.deepEqual(errors, []);
    console.log("PASS: mobile authoring and operation selection");
} finally {
    await browser.close();
}
