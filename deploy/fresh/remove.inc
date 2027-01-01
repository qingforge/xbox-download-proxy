  :foreach x in=[/system/scheduler/find where name="xbox-proxy" and comment="xbox-native-@MARK@"] do={/system/scheduler/remove $x}
  :delay 1s
  :if ([:len [/system/script/job/find where script="xbox-proxy"]]>0) do={:error "wait for agent and retry"}
  :foreach x in=[/system/script/find where name="xbox-proxy" and comment="xbox-native-@MARK@"] do={/system/script/remove $x}
  :foreach x in=[/container/find where (name="xbox-proxy" or name="xbox-previous") and interface=veth-xbox and comment~"^xbox-managed-v"] do={
   :if ([/container/get $x running]) do={/container/stop $x}
   :local waitN 0
   :while ($waitN<30 && ![/container/get $x stopped]) do={:delay 1s;:set waitN ($waitN+1)}
   :if (![/container/get $x stopped]) do={:error "keep isolation until stopped"}
   /container/remove $x
   :delay 2s
  }
  :if ([:len [/container/find where interface="veth-xbox"]]>0) do={:error "keep isolation; check container"}
  :if ([:len [/file/find where name="xbox-state/native-agent.pub"]]=1) do={
   :local pin [:pick [/file/get [find where name="xbox-state/native-agent.pub"] contents] 0 64]
   :foreach x in=[/certificate/find where name="xbox-agent-ca" and fingerprint=$pin and trust-store=fetch] do={/certificate/remove $x}
  }
  :foreach x in=[/container/envs/find where list="xbox-proxy" and key~"^XBOX_DOWNLOAD_PROXY_"] do={/container/envs/remove $x}
  :foreach x in=[/container/mounts/find where list="xbox-proxy" and dst="/state" and src="/xbox-state"] do={/container/mounts/remove $x}
  :foreach x in=[/ip/firewall/nat/find where comment=$tag] do={/ip/firewall/nat/remove $x}
  :foreach x in=[/ip/firewall/filter/find where comment=$tag or comment="xbox-check-@MARK@" or comment="xbox-pause-@MARK@"] do={/ip/firewall/filter/remove $x}
  :foreach x in=[/ipv6/firewall/filter/find where comment=$tag] do={/ipv6/firewall/filter/remove $x}
  :foreach x in=[/ip/firewall/address-list/find where (comment=$tag or comment="xbox-check-@MARK@") and !dynamic] do={/ip/firewall/address-list/remove $x}
  :foreach x in=[/ip/address/find where interface=veth-xbox and comment=$tag] do={/ip/address/remove $x}
  :foreach x in=[/interface/veth/find where name="veth-xbox" and comment=$tag] do={/interface/veth/remove $x}
