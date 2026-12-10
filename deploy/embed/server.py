"""papaya-embed: a small local embedding model for the Conductor's memory.

An OpenAI-compatible POST /v1/embeddings (and GET /healthz) serving
bge-small-en-v1.5 (384 dimensions, ONNX on the CPU, via fastembed). It runs
in its own container next to the hub, with a hard memory cap set by the
container (about 600 MB), and only on the hub's private network: nothing it
is given leaves the machine.
"""
import json
import os
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

from fastembed import TextEmbedding

MODEL = os.environ.get("EMBED_MODEL", "BAAI/bge-small-en-v1.5")
THREADS = int(os.environ.get("EMBED_THREADS", "2"))
MAX_TEXTS = 256
MAX_CHARS = 8000

M = TextEmbedding(MODEL, cache_dir="/models", threads=THREADS)
list(M.embed(["warm up"]))


class H(BaseHTTPRequestHandler):
    def log_message(self, *a):
        pass

    def _send(self, code, obj):
        b = json.dumps(obj).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(b)))
        self.end_headers()
        self.wfile.write(b)

    def do_GET(self):
        if self.path == "/healthz":
            self._send(200, {"ok": True, "model": MODEL})
        else:
            self._send(404, {"error": "not found"})

    def do_POST(self):
        if self.path.rstrip("/") != "/v1/embeddings":
            return self._send(404, {"error": "not found"})
        n = int(self.headers.get("Content-Length") or 0)
        if n > 4 << 20:
            return self._send(413, {"error": "too large"})
        try:
            req = json.loads(self.rfile.read(n) or b"{}")
        except ValueError:
            return self._send(400, {"error": "bad json"})
        inp = req.get("input", [])
        inp = [inp] if isinstance(inp, str) else inp
        if not isinstance(inp, list) or len(inp) > MAX_TEXTS:
            return self._send(400, {"error": "input: a string or at most %d strings" % MAX_TEXTS})
        texts = [str(x)[:MAX_CHARS] for x in inp]
        t = time.time()
        vecs = [v.tolist() for v in M.embed(texts, batch_size=32)]
        self._send(200, {"object": "list", "model": MODEL, "ms": round((time.time() - t) * 1000, 1),
                         "data": [{"object": "embedding", "index": i, "embedding": v} for i, v in enumerate(vecs)]})


ThreadingHTTPServer(("0.0.0.0", int(os.environ.get("PORT", "8099"))), H).serve_forever()
