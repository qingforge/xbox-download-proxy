"""Render the shared RouterOS action allowlist. No application credentials."""
from pathlib import Path
root=Path(__file__).resolve().parents[2]

def source():
    body=(root/'deploy/routeros-dns-bridge.rsc').read_text()
    hosts=body.split(':local hosts ',1)[1].splitlines()[0]
    if len(hosts.split(';'))!=17:raise ValueError('host list changed')
    agent=(root/'internal/rosconsole/agent.rsc.tmpl').read_text()
    agent=agent[agent.index('/system/script/add'):agent.rindex('/system/scheduler/add')]
    agent=agent.replace('xbox-local-agent','xbox-proxy').replace('xbox-console-','xbox-native-')
    agent=agent.replace(':local url "https://@CLIENT@:19443/agent"', ''':local url "https://172.29.253.2:18443/routeros/agent"
        :local gw [/interface/veth/get [find name="veth-xbox"] gateway]
        :local secretKey [/container/envs/get [find where list="xbox-proxy" and key="XBOX_DOWNLOAD_PROXY_NATIVE_TOKEN"] value]
        :if ([:len $secretKey]!=64) do={:error "missing token"}''').replace('@TOKEN@','$secretKey').replace('@ROUTER@','$gw')
    agent=agent.replace('    :local state "mismatch"','    :if ([:len $cid]!=1 || ![/container/get $cid running]) do={:return 0}\n    :local state "mismatch"')
    agent=agent[:agent.index('            :if ($op="start")')]+ '            :if ($op="boot-on"'+agent.split('} else={:if ($op="boot-on"',1)[1]
    agent=agent.replace('unsupported"}}}}}', 'unsupported"}}}')
    agent='\n'.join(line for line in agent.splitlines() if 'do={/container/start' not in line and 'do={/container/stop' not in line)
    agent=agent.replace('@DNS@',body.split('# BEGIN scoped DNS operations')[1].split('# END scoped DNS operations')[0])
    agent=agent.replace(':if ([:len $jid]=0) do={:return 0}', ':if ([:typeof $jid]="str" && [:len $jid]=0) do={:return 5}')
    return agent,hosts
