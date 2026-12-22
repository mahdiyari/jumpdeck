"""Visitors for the demo shop: between about 3 and 40 requests a second, rising and falling every ten minutes."""
import math
import random
import time
import urllib.request
from concurrent.futures import ThreadPoolExecutor

PATHS = ["/"] * 6 + ["/products"] * 6 + [f"/products/{i}" for i in range(1, 9)] * 2 + ["/cart"] * 4 + ["/checkout"] * 2
AGENTS = [
    "Mozilla/5.0 (X11; Linux x86_64; rv:146.0) Gecko/20100101 Firefox/146.0",
    "Mozilla/5.0 (iPhone; CPU iPhone OS 18_6 like Mac OS X) Mobile/15E148 Safari/604.1",
    "Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/143.0.0.0 Safari/537.36",
]
# Addresses reserved for documentation (RFC 5737), so none belongs to a real person.
VISITORS = [f"{net}.{random.randint(1, 254)}" for net in ("192.0.2", "198.51.100", "203.0.113") for _ in range(40)]


def visit():
    path = "/wp-login.php" if random.random() < 0.01 else random.choice(PATHS)
    headers = {"X-Forwarded-For": random.choice(VISITORS), "User-Agent": random.choice(AGENTS)}
    try:
        urllib.request.urlopen(urllib.request.Request("http://hermes.lan" + path, headers=headers), timeout=10).read()
    except OSError:
        pass  # a 404, or the VMs are still starting


with ThreadPoolExecutor(16) as pool:
    while True:
        rate = 21 - 18 * math.cos(time.time() * 2 * math.pi / 600)
        if pool._work_queue.qsize() < 50:
            pool.submit(visit)
        time.sleep(random.expovariate(rate))
