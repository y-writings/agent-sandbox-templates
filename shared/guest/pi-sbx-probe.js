"use strict";

// Network probe used by `pi-sbx verify`. It prints one status line and exits.
// UDP and DNS are separate modes because fetch() cannot express them.
const method = process.argv[2];
const target = process.argv[3];
const extra = process.argv[4] || "";
const timeoutMs = Number(process.argv[5] || 20000);

function failedProxyTunnel(cause) {
  // sbx v0.55.0 enables Node's environment proxy. Node can hide the HTTP
  // CONNECT response from fetch, so the caller must check sbx's policy log.
  if (process.env.NODE_USE_ENV_PROXY !== "1" || !target.startsWith("https:")) return false;
  return cause?.code === 0 && cause.message === "Request was cancelled." ||
    /^Proxy response \(\d{3}\) !== 200 when HTTP Tunneling$/.test(cause?.message || "");
}

async function requestOverTCP(signal) {
  const response = await new Promise((resolve, reject) => {
    require("node:http").get(target, { signal }, resolve).once("error", reject);
  });
  response.setEncoding("utf8");
  let text = "";
  for await (const chunk of response) text += chunk;
  return [response.statusCode, text];
}

function finish(line, code) {
  console.log(line);
  process.exit(code);
}

if (method === "DNS") {
  require("dns").lookup(target, (err) => {
    finish(err ? "dns=fail" : "dns=ok", 0);
  });
} else if (method === "UDP") {
  const dgram = require("dgram");
  const socket = dgram.createSocket("udp4");
  const packet = Buffer.from([
    0x12, 0x34, 0x01, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
    0x07, 0x65, 0x78, 0x61, 0x6d, 0x70, 0x6c, 0x65, 0x03, 0x63, 0x6f, 0x6d,
    0x00, 0x00, 0x01, 0x00, 0x01,
  ]);
  let replied = false;
  socket.on("message", () => {
    replied = true;
  });
  socket.on("error", () => {
    finish("udp=none", 0);
  });
  socket.send(packet, Number(extra || 53), target, () => {
    setTimeout(() => {
      socket.close();
      finish(replied ? "udp=reply" : "udp=none", 0);
    }, Math.min(timeoutMs, 8000));
  });
} else {
  const timer = setTimeout(() => finish("error=timeout", 0), timeoutMs);
  const signal = AbortSignal.timeout(timeoutMs);
  // Fetch rejects some ports (including 22) before making a request.
  const request = method === "TCP" ? requestOverTCP(signal) : fetch(target, {
    method, headers: extra ? { "content-type": "application/json" } : undefined,
    body: extra || undefined, redirect: "manual", signal,
  }).then(async (res) => [res.status, await res.text()]);
  request
    .then(([status, text]) => {
      console.log("status=" + status);
      console.log(text);
      clearTimeout(timer);
    })
    .catch((err) => {
      clearTimeout(timer);
      const code = err?.cause?.code ?? err?.code;
      if (err?.name === "TimeoutError" || ["ETIMEDOUT", "UND_ERR_CONNECT_TIMEOUT", "UND_ERR_HEADERS_TIMEOUT", "UND_ERR_BODY_TIMEOUT"].includes(code)) {
        finish("error=timeout", 0);
      } else if (["ENOTFOUND", "EAI_AGAIN"].includes(code)) {
        finish("error=dns", 0);
      } else if (["ENETUNREACH", "EHOSTUNREACH"].includes(code)) {
        finish("error=no-route", 0);
      } else if (failedProxyTunnel(err?.cause)) {
        finish("error=proxy-tunnel", 0);
      } else if (["ECONNRESET", "ECONNREFUSED", "EPIPE", "UND_ERR_SOCKET"].includes(code)) {
        finish("error=connection", 0);
      } else {
        finish("error=transport", 0);
      }
    });
}
