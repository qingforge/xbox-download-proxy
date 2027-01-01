from argparse import Namespace
import unittest
from deploy import routeros, dns_guard


class DNSInstall(unittest.TestCase):
    def setUp(self):
        self.args = Namespace(dns_mode="standalone", dns_networks="192.168.50.0/24", dns_port=1053,
                              dns_upstream="223.5.5.5,119.29.29.29", port=18080, listen="172.24.8.2",
                              sources="", state_mount="xbox-state")

    def test_scope(self):
        for mode in ("conditional", "standalone", "benchmark"):
            self.args.dns_mode = mode
            env = routeros.dns_env(self.args)
            self.assertEqual(env["XBOX_DOWNLOAD_PROXY_DNS_MODE"], mode)
            self.assertEqual(env["XBOX_DOWNLOAD_PROXY_DNS_NETWORKS"], "192.168.50.0/24")
        for key, value in [("dns_mode", "other"), ("dns_port", 53), ("dns_networks", "0.0.0.0/0"),
                           ("dns_networks", "192.168.1.5/24"), ("dns_networks", "8.8.8.8"),
                           ("dns_upstream", self.args.listen), ("state_mount", "")]:
            with self.subTest(key=key, value=value), self.assertRaises(ValueError):
                routeros.dns_env(Namespace(**{**vars(self.args), key: value}))

    def test_guard_builds_disabled_only(self):
        for mode in ("conditional", "standalone"):
            rules, rollback = dns_guard.render(mode, self.args.listen, gateway="192.168.50.1",
                                                network=self.args.dns_networks, interface="lan")
            for line in rules.splitlines():
                if "/add " in line:
                    self.assertIn("disabled=yes", line)
            self.assertNotIn("dhcp", rules)
            self.assertNotIn("remove", rules)
            self.assertIn("server-port=1053", rules)
            self.assertIn("on-error", rules)
            self.assertTrue(all('where comment="xbox-download-proxy-dns"' in s for s in rollback.splitlines()))
            self.assertEqual(rules.count("type=FWD"), 4 if mode == "conditional" else 0)
            self.assertEqual("chain=dstnat" in rules, mode == "standalone")

    def test_strict_domains_and_lan(self):
        for args in ({"domains": ["*.xboxlive.cn"]}, {"domains": ['a";/quit']}, {"domains": []}):
            with self.assertRaises(ValueError):
                dns_guard.render("conditional", self.args.listen, **args)
        with self.assertRaises(ValueError):
            dns_guard.render("standalone", self.args.listen, gateway="172.24.8.1", network="172.24.8.0/24", interface="lan")
