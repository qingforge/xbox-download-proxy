# Optional DNS-only agent for RouterOS 7.25.2. Configure the three local values.
# Trust the dedicated management certificate first. Never disable verification.
# This script does not enable or redirect DNS. A pre-existing script is not overwritten.
:if ([:len [/system/script/find where name="xbox-dns-agent"]] > 0 || [:len [/system/scheduler/find where name="xbox-dns-agent"]] > 0) do={:error "existing agent"}
/system/script/add name="xbox-dns-agent" policy=read,write,test dont-require-permissions=no source={
    :local serverIP "172.24.8.2"
    :local dnsPort "1053"
    :local credential "CHANGE-ME"
    :if ([:len $credential]<32) do={:error "set independent DNS agent token"}
    :local endpoint ($serverIP . ":" . $dnsPort)
    :local url ("https://" . $serverIP . ":18443/api/v1/routeros/dns-agent")
    :local hdr ("X-DNS-Bridge-Token: " . $credential . ",Content-Type: application/json")
    :local resp [/tool/fetch url=$url check-certificate=yes http-max-redirect-count=0 http-header-field=$hdr http-method=post http-data=("{\"Endpoint\":\"" . $endpoint . "\"}") output=user as-value]
    :local job [:deserialize from=json value=($resp->"data") options=json.no-string-conversion]
    :local jid ($job->"ID")
    :if ([:len $jid]=0) do={:return 0}
    :local op ($job->"Action")
    :local preview ($job->"Preview")
    :local bits ($job->"Bits")
    :local mark ($job->"Tag")
    :local prefix "xbox-download-proxy-dns"
    :local base ($prefix . "-" . $serverIP . "-" . $dnsPort . "-")
    :local hosts {"assets1.xboxlive.cn";"assets1.xboxlive.com";"assets2.xboxlive.cn";"assets2.xboxlive.com";"d1.xboxlive.cn";"d1.xboxlive.com";"d2.xboxlive.cn";"d2.xboxlive.com";"dlassets.xboxlive.cn";"dlassets.xboxlive.com";"dlassets2.xboxlive.cn";"dlassets2.xboxlive.com";"gs2.ww.prod.dl.playstation.net";"gst.prod.dl.playstation.net";"xvcf1.xboxlive.com";"xvcf2.xboxlive.com";"zeus.dl.playstation.net"}
    :local chosen [:toarray ""]
    :local success false
    :local msg "invalid operation, endpoint or domain set"
    :local stamp "v1"
    :local total 0
    :do {
        # BEGIN scoped DNS operations
        :if (($job->"Endpoint")!=$endpoint || [:typeof $preview]!="bool" || ($op!="install" && $op!="rollback" && $op!="cleanup") || [:len $bits]!=17) do={:error "scope"}
        :local mask 0
        :for i from=0 to=16 do={
            :local digit [:pick $bits $i ($i+1)]
            :if ($digit!="0" && $digit!="1") do={:error "bit"}
            :set mask ($mask*2)
            :if ($digit="1") do={:set chosen ($chosen,($hosts->$i)); :set mask ($mask+1)}
        }
        :local hex ""
        :while ($mask>0) do={
            :local d ($mask % 16)
            :set hex ([:pick "0123456789abcdef" $d ($d+1)] . $hex)
            :set mask ($mask/16)
        }
        :if ($op="cleanup") do={
            :if ([:len $chosen]>0 || $mark!=($base . "*")) do={:error "cleanup scope"}
        } else={
            :if ([:len $chosen]=0 || $mark!=($base . $hex)) do={:error "plan scope"}
        }
        :local dest [:toip $serverIP]
        :local jobs [:toarray ""]
        :local records [:toarray ""]
        :local ports [:toarray ""]
        :set msg "conflict or enabled rule; no changes"
        :if ($op="install") do={
            :if ([:len [/system/scheduler/find where name=$prefix]]>0) do={:error "scheduler"}
            :if ([:len [/ip/dns/static/find where comment~"^xbox-download-proxy-dns-"]]>0 || [:len [/ip/firewall/nat/find where comment~"^xbox-download-proxy-dns-"]]>0) do={:error "existing plan"}
            :foreach host in=$chosen do={:if ([:len [/ip/dns/static/find where name=$host]]>0) do={:error "existing host"}}
            :set total ([:len $chosen]+3)
        } else={
            :foreach kind in={"schedule";"forward";"port"} do={
                :local ids [:toarray ""]
                :if ($kind="schedule") do={:set ids [/system/scheduler/find where name=$prefix]}
                :if ($kind="forward") do={:set ids [/ip/dns/static/find where type=FWD and forward-to=$dest and comment~"^xbox-download-proxy-dns-"]}
                :if ($kind="port") do={:set ids [/ip/firewall/nat/find where chain=output and action=dst-nat and dst-address=$dest and dst-port=53 and to-addresses=$dest and to-ports=$dnsPort and comment~"^xbox-download-proxy-dns-"]}
                :foreach id in=$ids do={
                    :local tag ""
                    :local active true
                    :local detail ""
                    :if ($kind="schedule") do={:set tag [/system/scheduler/get $id comment]; :set active (![/system/scheduler/get $id disabled])}
                    :if ($kind="forward") do={:set tag [/ip/dns/static/get $id comment]; :set active (![/ip/dns/static/get $id disabled])}
                    :if ($kind="port") do={:set tag [/ip/firewall/nat/get $id comment]; :set active (![/ip/firewall/nat/get $id disabled])}
                    :local tail [:pick $tag [:len $base] [:len $tag]]
                    :if ([:pick $tag 0 [:len $base]]=$base && $tail~"^[1-9a-f][0-9a-f]?[0-9a-f]?[0-9a-f]?[0-9a-f]?\$" && ($op="cleanup" || $tag=$mark)) do={
                        :if ($active) do={:error "enabled"}
                        :if ($kind="forward") do={
                            :set detail [/ip/dns/static/get $id name]
                            :local known false
                            :foreach domain in=$hosts do={:if ($domain=$detail) do={:set known true}}
                            :if (!$known || [/ip/dns/static/get $id match-subdomain]) do={:error "unknown rule"}
                        }
                        :if ($kind="port") do={
                            :set detail [:tostr [/ip/firewall/nat/get $id protocol]]
                            :if ($detail!="tcp" && $detail!="udp" && $detail!="6" && $detail!="17") do={:error "unexpected protocol"}
                        }
                        :if ($kind="schedule") do={:set jobs ($jobs,$id)}
                        :if ($kind="forward") do={:set records ($records,$id)}
                        :if ($kind="port") do={:set ports ($ports,$id)}
                        :set stamp ($stamp . "|" . $kind . $id . ":" . $tail . ":" . $detail)
                        :set total ($total+1)
                    }
                }
            }
        }
        :if ([:len $stamp]>1800) do={:error "too many entries"}
        :if ($preview) do={
            :set msg ("preview " . $op . " disabled entries only")
        } else={
            :set msg "rules changed; preview again"
            :if ($stamp!=($job->"Stamp") || $total!=($job->"Count")) do={:error "changed"}
            :set msg "partial change possible; check preview"
            :if ($op="install") do={
                :foreach proto in={"udp";"tcp"} do={
                    /ip/firewall/nat/add chain=output protocol=$proto dst-address=$dest dst-port=53 action=dst-nat to-addresses=$dest to-ports=$dnsPort disabled=yes comment=$mark
                }
                :foreach host in=$chosen do={/ip/dns/static/add type=FWD name=$host match-subdomain=no forward-to=$dest disabled=yes comment=$mark}
                /system/scheduler/add name=$prefix interval=30s start-time=startup policy=read,write,test disabled=yes comment=$mark on-event={
                    :local tag [/system/scheduler/get [find where name="xbox-download-proxy-dns"] comment]
                    :local rules [/ip/dns/static/find where type=FWD and comment=$tag]
                    :local nat [/ip/firewall/nat/find where chain=output and protocol=udp and comment=$tag]
                    :local healthy false
                    :do {
                        :local name1 [/ip/dns/static/get ($rules->0) name]
                        :local address1 [/ip/firewall/nat/get ($nat->0) to-addresses]
                        :local port1 [/ip/firewall/nat/get ($nat->0) to-ports]
                        :local answer [:resolve domain-name=$name1 server=$address1 server-port=$port1 type=ipv4]
                        :if ([:typeof $answer]="ip") do={:set healthy true}
                    } on-error={}
                    :foreach rule in=$rules do={
                        :if ($healthy && [/ip/dns/static/get $rule disabled]) do={/ip/dns/static/enable $rule}
                        :if (!$healthy && ![/ip/dns/static/get $rule disabled]) do={/ip/dns/static/disable $rule}
                    }
                }
            } else={
                :foreach id in=$jobs do={/system/scheduler/remove $id}
                :foreach id in=$records do={/ip/dns/static/remove $id}
                :foreach id in=$ports do={/ip/firewall/nat/remove $id}
            }
            :set msg ("completed " . $op)
        }
        # END scoped DNS operations
        :set success true
    } on-error={}
    :if ([:len $stamp]>1800) do={:set success false; :set msg "too many entries, use manual review"; :set stamp ""}
    :local result {"Endpoint"=$endpoint;"ID"=$jid;"OK"=$success;"Count"=$total;"Stamp"=$stamp;"Message"=$msg}
    /tool/fetch url=$url check-certificate=yes http-max-redirect-count=0 http-header-field=$hdr http-method=post http-data=[:serialize to=json value=$result options=json.no-string-conversion] output=none
}
/system/scheduler/add name="xbox-dns-agent" interval=10s start-time=startup policy=read,write,test on-event="/system/script/run xbox-dns-agent"
