:local verify do={
    :local path $1
    :local sizeBytes $2
    :local expected $3
    :if ([:len [/file/find where name=$path and size=$sizeBytes]]!=1 || $sizeBytes<1048576 || $sizeBytes>33554432 || [:len $expected]!=128) do={:error "image size"}
    :local acc ""
    :local pos 0
    :while ($pos<$sizeBytes) do={
        :local chunk ([/file/read file=$path offset=$pos chunk-size=32768 as-value]->"data")
        :if ([:len $chunk]=0 || [:len $chunk]>32768) do={:error "image read"}
        :set pos ($pos+[:len $chunk])
        :set acc [:convert ($acc . $chunk) from=raw transform=sha512 to=hex]
    }
    :if ($pos!=$sizeBytes || $acc!=$expected) do={:error "image integrity"}
}
