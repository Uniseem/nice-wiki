import ipaddress
import json
import os
import ssl
import urllib.parse
import urllib.request

import certifi

from docreader.utils import ssrf, ssrf_proxy


SYNTHETIC = ipaddress.ip_network("198.18.0.0/15")


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, request, file, code, message, headers, new_url):
        return None


def configure():
    if os.environ.get("NICE_WIKI_DOH_ON_FAKE_IP") == "0":
        return
    original = ssrf._resolve_host_ips
    opener = urllib.request.build_opener(
        urllib.request.ProxyHandler({}), NoRedirect(),
        urllib.request.HTTPSHandler(context=ssl.create_default_context(cafile=certifi.where())),
    )

    def resolve(host):
        addresses, error = original(host)
        if error or not addresses or not all(address in SYNTHETIC for address in addresses):
            return addresses, error
        try:
            ipaddress.ip_address(host)
            return addresses, error
        except ValueError:
            pass
        try:
            for kind, record in (("A", 1), ("AAAA", 28)):
                query = urllib.parse.urlencode({"name": host, "type": kind})
                request = urllib.request.Request("https://1.1.1.1/dns-query?" + query,
                                                 headers={"accept": "application/dns-json"})
                with opener.open(request, timeout=4) as response:
                    payload = json.loads(response.read(65536))
                resolved = tuple(ipaddress.ip_address(row["data"]) for row in payload.get("Answer", [])
                                 if row["type"] == record)
                if resolved:
                    return resolved, None
        except (OSError, ValueError, KeyError):
            pass
        return addresses, error

    ssrf._resolve_host_ips = ssrf_proxy._resolve_host_ips = resolve
