:if ($op="upgrade") do={
    :set msg "release lookup failed"
    :local origin "https://api.github.com/repos/qingforge/xbox-download-proxy/releases"
    :local record [/tool/fetch url=($origin . "/latest") check-certificate=yes http-header-field="User-Agent: RouterOS" http-max-redirect-count=0 output=user as-value]
    :local latest [:deserialize from=json value=($record->"data") options=json.no-string-conversion]
    :local arch [/system/resource/get architecture-name]
    :local metaId ""
    :local tarId ""
    :foreach asset in=($latest->"assets") do={
        :local assetId [:tostr ($asset->"id")]
        :if ($assetId~"^[0-9]+\$") do={
            :if (($asset->"name")="routeros.json") do={:set metaId $assetId}
            :if (($asset->"name")=("xbox-" . $arch . ".tar")) do={:set tarId $assetId}
        }
    }
    :if ([:len $metaId]=0 || [:len $tarId]=0) do={:error "incomplete release"}
    :local info [/tool/fetch url=($origin . "/assets/" . $metaId) http-header-field="Accept: application/octet-stream,User-Agent: RouterOS" check-certificate=yes http-max-redirect-count=4 output=user as-value]
    :local data [:deserialize from=json value=($info->"data") options=json.no-string-conversion]
    :if (($latest->"tag_name")!=($data->"version")) do={:error "version mismatch"}
    :local rel ($data->"version")
    :local fmt ($data->"format")
    :local item ($data->$arch)
    :local bytes [:tonum ($item->"size")]
    :local hash ($item->"chain")
    :local image ($item->"image")
    :set msg "invalid release metadata"
    :local number do={
        :if (!($1~"^v[0-9]+[.][0-9]+[.][0-9]+\$") || [:len $1]>16) do={:error "version"}
        :local text [:pick $1 1 [:len $1]]
        :local num 0
        :for i from=1 to=3 do={
            :local pos [:find $text "."]
            :if ($i=3) do={:set pos [:len $text]}
            :local word [:pick $text 0 $pos]
            :if ([:len $word]>4 || ([:len $word]>1 && [:pick $word 0 1]="0")) do={:error "range"}
            :set num ($num*10000+[:tonum $word])
            :set text [:pick $text ($pos+1) [:len $text]]
        }
        :return $num
    }
    :local target [$number $rel]
    :local current [$number $appVersion]
    :if ($fmt!="xbox-1" || [:len $hash]!=128 || [:len $image]!=64 || !($hash~"^[a-f0-9]+\$") || !($image~"^[a-f0-9]+\$") || $bytes<1048576 || $bytes>33554432) do={:error "invalid"}
    :set stamp ("upgrade|" . $appVersion . "|" . $rel . "|" . $arch . "|" . $image . "|" . $bytes . "|" . $hash)
    :set total 0
    :if ($target>$current) do={:set total 1}
    :set msg "release checked"
    :if (!$preview) do={
        :set msg "release changed; check again"
        :if ($total!=1 || ($job->"Stamp")!=$stamp || ($job->"Count")!=1) do={:error "stale"}
        :local stageFile "xbox-next.tar"
        :local stageRoot ("/xbox-slot-" . [:pick $image 0 12])
        :set msg "check resources and inactive slots"
        :if ([/system/resource/get free-memory]<268435456 || [/system/resource/get free-hdd-space]<134217728 || [:len [/container/find where name="xbox-stage"]]>0 || [:len [/file/find where name=$stageFile or name=[:pick $stageRoot 1 [:len $stageRoot]]]]>0) do={:error "busy"}
        :local old [/container/find where name="xbox-previous"]
        :if ([:len $old]>0) do={
            :if ([:len $old]!=1) do={:error "occupied"}
            :local oldImage [:tostr [/container/get $old image-id]]
            :local oldPath [:tostr [/container/get $old root-dir]]
            :local oldTag [:tostr [/container/get $old comment]]
            :if ([:len $oldImage]!=64 || [:pick $oldTag ([:len $oldTag]-64) [:len $oldTag]]!=$oldImage || ($oldPath!="/xbox-root" && $oldPath!=("/xbox-slot-" . [:pick $oldImage 0 12])) || [:tostr [/container/get $old envlists]]!="xbox-proxy" || [:tostr [/container/get $old mountlists]]!="xbox-proxy") do={:error "not our backup"}
            :if ([:len [/container/find where name="xbox-previous" and interface="veth-xbox" and privileged=no and stopped and start-on-boot=no and comment~"^xbox-managed-v"]]!=1) do={:error "occupied"}
        }
        :local probe do={
            :local chk [/tool/fetch url=($1 . "/ready") src-address=172.29.253.1 check-certificate=yes http-max-redirect-count=0 http-header-field=$2 http-method=post http-data="{}" output=user as-value]
            :return ($chk->"data")
        }
        :local idFile "xbox-state/upgrade-status.txt"
        :if ([:len [/file/find where name=$idFile]]=0) do={/file/add name=$idFile contents="preparing"}
        :local fid [/file/find where name=$idFile]
        :local stage ""
        :local switched false
        :local renamed false
        :local wasAuto [/container/get $cid start-on-boot]
        :do {
            :set msg "release download failed"
            /file/set $fid contents=("downloading " . $rel)
            :local got [/tool/fetch url=($origin . "/assets/" . $tarId) http-header-field="Accept: application/octet-stream,User-Agent: RouterOS" dst-path=$stageFile check-certificate=yes http-max-redirect-count=4 as-value]
            :set msg "image verification failed"
            @VERIFY@
            $verify $stageFile $bytes $hash
            :set msg "image extraction failed"
            /file/set $fid contents=("verified " . $rel)
            /container/add name=xbox-stage file=$stageFile interface=veth-xbox root-dir=$stageRoot dns=223.5.5.5,119.29.29.29 envlists=xbox-proxy mountlists=xbox-proxy logging=yes start-on-boot=no memory-high=134217728 memory-max=268435456 comment=("xbox-managed-" . $rel . "-" . $image)
            :delay 2s
            :local i 0
            :while ($i<90 && [:len [/container/find where name="xbox-stage" and stopped]]=0) do={:delay 1s; :set i ($i+1)}
            :set stage [/container/find where name="xbox-stage" and interface="veth-xbox" and stopped and image-id=$image and privileged=no]
            :if ([:len $stage]!=1) do={:error "verify"}
            :set msg "busy or confirmation expired"
            :if ([$probe $url $hdr]!=("idle " . $appVersion . " " . $jid) || [:len [/ip/firewall/connection/find where dst-address=172.29.253.2 and dst-port=18080 and tcp-state=established]]>0) do={:error "busy"}
            :if ([:len $old]=1) do={/container/remove $old; :delay 2s}
            :set msg "switch failed"
            /file/set $fid contents=("switching " . $rel)
            :set switched true
            /container/stop $cid
            :set i 0
            :while ($i<30 && ![/container/get $cid stopped]) do={:delay 1s;:set i ($i+1)}
            :if (![/container/get $cid stopped]) do={:error "not stopped"}
            /container/set $cid name=xbox-previous start-on-boot=no
            :set renamed true
            /container/set $stage name=xbox-proxy
            /container/start $stage
            :local ok false
            :set i 0
            :while (!$ok && $i<20) do={
                :delay 2s
                :do {:if ([$probe $url $hdr]=("live " . $rel)) do={:set ok true}} on-error={}
                :set i ($i+1)
            }
            :if (!$ok) do={:error "health"}
            /container/set $stage start-on-boot=$wasAuto
            /file/set $fid contents=("installed " . $rel)
        } on-error={
            :if ($switched) do={
                :if ([/container/get $stage running]) do={/container/stop $stage}
                :local n 0
                :while ($n<30 && ![/container/get $stage stopped]) do={:delay 1s;:set n ($n+1)}
                :if (![/container/get $stage stopped]) do={:error "inspect transition"}
                :if ($renamed) do={
                    /container/set $stage name=xbox-stage start-on-boot=no
                    /container/set $cid name=xbox-proxy start-on-boot=$wasAuto
                }
                :if ([/container/get $cid stopped]) do={/container/start $cid}
                :set msg "reverted"
            }
            /file/set $fid contents=($msg . " " . $rel)
            :foreach failed in=[/container/find where name="xbox-stage" and interface="veth-xbox" and stopped and root-dir=$stageRoot] do={/container/remove $failed}
            :foreach f in=[/file/find where name=$stageFile] do={/file/remove $f}
            :error "upgrade failed"
        }
        :foreach f in=[/file/find where name=$stageFile] do={/file/remove $f}
        :return 0
    }
} else={
