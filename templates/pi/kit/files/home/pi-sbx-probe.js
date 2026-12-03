"use strict";

// Network probe used by `pi-sbx verify`. It prints one status line and exits.
// UDP and DNS are separate modes because fetch() cannot express them.
const method = process.argv[2];
const target = process.argv[3];
const extra = process.argv[4] || "";
const timeoutMs = Number(process.argv[5] || 20000);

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
  fetch(target, {
    method,
    headers: extra ? { "content-type": "application/json" } : undefined,
    body: extra || undefined,
    redirect: "manual",
    signal: AbortSignal.timeout(timeoutMs),
  })
    .then(async (res) => {
      const text = await res.text();
      console.log("status=" + res.status);
      console.log(text);
      clearTimeout(timer);
    })
    .catch((err) => {
      clearTimeout(timer);
      const code = err?.cause?.code;
      if (err?.name === "TimeoutError" || ["ETIMEDOUT", "UND_ERR_CONNECT_TIMEOUT", "UND_ERR_HEADERS_TIMEOUT", "UND_ERR_BODY_TIMEOUT"].includes(code)) {
        finish("error=timeout", 0);
      } else if (code === "ENOTFOUND") {
        finish("error=dns", 0);
      } else if (["ECONNRESET", "ECONNREFUSED", "EPIPE", "UND_ERR_SOCKET"].includes(code)) {
        finish("error=connection", 0);
      } else {
        finish("error=transport", 0);
      }
    });
}
