"""A stand-in for the model endpoint: answers every /v1/messages with the text in reply.txt, after delay.txt seconds."""
import http.server, json, os, socketserver, sys, time

d = sys.argv[1]


class H(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        self.rfile.read(int(self.headers.get("content-length") or 0))
        with open(os.path.join(d, "requests.log"), "a", encoding="utf-8") as requests:
            requests.write(self.path + "\n")
        try:
            time.sleep(float(open(os.path.join(d, "delay.txt")).read() or 0))
        except Exception:
            pass
        text = open(os.path.join(d, "reply.txt"), encoding="utf-8").read()
        body = json.dumps({"model": "stub", "content": [{"type": "text", "text": "<next>%s</next>" % text}],
                           "usage": {"input_tokens": 1, "output_tokens": 1}, "stop_reason": "end_turn"}).encode()
        self.send_response(200)
        self.send_header("content-type", "application/json")
        self.send_header("content-length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *a):
        pass


class LoopbackServer(http.server.ThreadingHTTPServer):
    def server_bind(self):
        # Skip HTTPServer's socket.getfqdn() reverse-DNS lookup, which can stall >10s on macOS hosts.
        socketserver.TCPServer.server_bind(self)
        self.server_name = "127.0.0.1"
        self.server_port = self.server_address[1]


srv = LoopbackServer(("127.0.0.1", 0), H)
port_tmp = os.path.join(d, "port.tmp")
with open(port_tmp, "w", encoding="utf-8") as fh:
    fh.write(str(srv.server_address[1]))
os.replace(port_tmp, os.path.join(d, "port"))
srv.serve_forever()
