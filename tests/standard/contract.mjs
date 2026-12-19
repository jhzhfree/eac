// Isolated console check against built assets with a mocked control plane.
import { chromium } from "playwright";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
const read = (path) => readFileSync(new URL("../../" + path, import.meta.url));
const rest = JSON.parse(read("examples/assets/connectors.json"));
const doc = read("examples/assets/openapi.json");
const state = {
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
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    const commands = [];
    await page.route("**/*", (route) => {
        const req = route.request(),
            path = new URL(req.url()).pathname;
        if (path.startsWith("/admin/")) {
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
    await page.locator("input[type=file]").setInputFiles({
        name: "asset.json",
        mimeType: "application/json",
        buffer: doc,
    });
    await page
        .locator("select")
        .filter({ hasText: "lookup" })
        .selectOption("enable");
    await Promise.all([
        page.waitForResponse("**/admin/v1/imports"),
        click("Stage import"),
    ]);
    assert.equal(commands[1].OperationID, "enable");
    assert.equal(commands[1].Document, doc.toString());
    state.rest = JSON.parse(read("examples/assets/branch.json"));
    state.accounts = {
        east: { system: "assets", project: "branch", write: true },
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
    state.actor = { ID: "operator", Role: "operator" };
    await page.reload();
    page.on("dialog", (d) => d.accept());
    await Promise.all([
        page.waitForResponse("**/admin/v1/commands"),
        click("Disable"),
    ]);
    assert.equal(commands.at(-1).Action, "block");
    assert.equal(commands.at(-1).ID, "account/assets/east");
    assert.deepEqual(errors, []);
    console.log("PASS: mobile authoring and operation selection");
} finally {
    await browser.close();
}
