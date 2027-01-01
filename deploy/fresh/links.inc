    # Optional interface counters. A missing counter must not break the heartbeat.
    :local links ""
    :do {
        :local portNames [:toarray $lineIf]
        :foreach p in=[/interface/pppoe-client/find] do={
            :local portName [/interface/pppoe-client/get $p name]
            :if ([:len $portNames]<8 && $portName!=$lineIf && [:len $portName]<=48 && ($portName~"^[A-Za-z0-9_-]+\$")) do={:set portNames ($portNames,$portName)}
        }
        :foreach memberId in=[/interface/list/member/find where list="WAN" and !disabled] do={
            :local memberName [:tostr [/interface/list/member/get $memberId interface]]
            :if ([:len $portNames]<8 && [:len $memberName]<=48 && ($memberName~"^[A-Za-z0-9_-]+\$") && [:typeof [:find $portNames $memberName]]!="num") do={:set portNames ($portNames,$memberName)}
        }
        :foreach portName in=$portNames do={
            :do {
                :local idx [/interface/find where name=$portName]
                :local isUp [:tostr [/interface/get $idx running]]
                :local addr ""
                :foreach entry in=[/ip/address/find where interface=$portName and !disabled] do={
                    :if ([:len $addr]=0 && $isUp="true") do={
                        :local prefix [:tostr [/ip/address/get $entry address]]
                        :set addr [:pick $prefix 0 [:find $prefix "/"]]
                    }
                }
                :local received ""
                :local sent ""
                :do {
                    :set received [:tostr [/interface/get $idx rx-byte]]
                    :set sent [:tostr [/interface/get $idx tx-byte]]
                } on-error={}
                :set links ($links . $portName . "|" . $isUp . "|" . $addr . "|" . $received . "|" . $sent . ";")
            } on-error={}
        }
    } on-error={}
    :if ([:len $links]>0) do={:set ($stats->"Links") $links}
