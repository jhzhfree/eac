import { Client } from "@modelcontextprotocol/sdk/client/index.js";
import { StreamableHTTPClientTransport } from "@modelcontextprotocol/sdk/client/streamableHttp.js";
import { generateKeyPairSync, sign } from "node:crypto";

export async function enroll(base: string, ID: string, Invitation: string) {
    const { publicKey, privateKey } = generateKeyPairSync("ed25519");
    const PublicKey = publicKey
        .export({ type: "spki", format: "der" })
        .subarray(-32)
        .toString("hex");
    const post = async (data: object) => {
        const r = await fetch(base + "/enroll", {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ ID, ...data }),
        });
        if (!r.ok) throw Error("enrollment failed " + r.status);
        return ((await r.json()) as { value: string }).value;
    };
    const challenge = await post({ Action: "start", PublicKey, Invitation });
    return post({
        Action: "finish",
        Proof: sign(null, Buffer.from(challenge), privateKey).toString("hex"),
    });
}
export async function connect(base: string, service: string, token: string) {
    const client = new Client({ name: "eac-pilot", version: "0.1.0" });
    await client.connect(
        new StreamableHTTPClientTransport(new URL("/mcp/" + service, base), {
            requestInit: { headers: { Authorization: "Bearer " + token } },
        }),
    );
    return client;
}
