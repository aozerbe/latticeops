package hosttools

import (
	"os/exec"
	"strings"
)

type CoreToolSpec struct {
	Key         string
	Binaries    []string
	Description string
}

type DetectedCoreTool struct {
	Key         string `json:"key"`
	Binary      string `json:"binary"`
	Path        string `json:"path"`
	Description string `json:"description"`
}

var CoreTools = []CoreToolSpec{
	{Key: "nmap", Binaries: []string{"nmap"}, Description: "Network/port scanner; NMAP_PRIVILEGED=1 plus cap_net_raw enables SYN scans without root"},
	{Key: "masscan", Binaries: []string{"masscan"}, Description: "Very fast Internet-scale port scanner"},
	{Key: "subfinder", Binaries: []string{"subfinder"}, Description: "Passive subdomain discovery tool"},
	{Key: "amass", Binaries: []string{"amass"}, Description: "In-depth attack surface mapping and asset discovery"},
	{Key: "httpx", Binaries: []string{"httpx-pd", "httpx"}, Description: `Fast ProjectDiscovery HTTP prober (use -http-proxy "$HTTP_PROXY")`},
	{Key: "dnsx", Binaries: []string{"dnsx"}, Description: "Fast DNS toolkit and resolver"},
	{Key: "whatweb", Binaries: []string{"whatweb"}, Description: "Web technology fingerprinting scanner"},
	{Key: "wafw00f", Binaries: []string{"wafw00f"}, Description: "Web application firewall fingerprinting tool"},
	{Key: "ffuf", Binaries: []string{"ffuf"}, Description: `Fast web fuzzer (use -x "$HTTP_PROXY")`},
	{Key: "feroxbuster", Binaries: []string{"feroxbuster"}, Description: `Recursive content discovery (use --proxy "$HTTP_PROXY")`},
	{Key: "gobuster", Binaries: []string{"gobuster"}, Description: `Directory/DNS/vhost brute-forcer (use --proxy "$HTTP_PROXY")`},
	{Key: "nuclei", Binaries: []string{"nuclei"}, Description: `Template vulnerability scanner (use -proxy "$HTTP_PROXY")`},
	{Key: "nikto", Binaries: []string{"nikto"}, Description: `Web server scanner (use -useproxy "$HTTP_PROXY")`},
	{Key: "sqlmap", Binaries: []string{"sqlmap"}, Description: `SQL injection scanner (use --batch --proxy "$HTTP_PROXY")`},
	{Key: "dalfox", Binaries: []string{"dalfox"}, Description: "Fast XSS scanner and parameter analyzer"},
	{Key: "wpscan", Binaries: []string{"wpscan"}, Description: `WordPress scanner (use --proxy "$HTTP_PROXY")`},
	{Key: "katana", Binaries: []string{"katana"}, Description: "Fast web crawler and endpoint discovery tool"},
	{Key: "hydra", Binaries: []string{"hydra"}, Description: "Network login brute-force tool"},
	{Key: "sshpass", Binaries: []string{"sshpass"}, Description: "Non-interactive SSH password helper for credential validation"},
	{Key: "ssh_client", Binaries: []string{"ssh", "ssh-keyscan"}, Description: "OpenSSH client for remote shell and host-key discovery"},
	{Key: "john", Binaries: []string{"john"}, Description: "John the Ripper password cracker"},
	{Key: "hashcat", Binaries: []string{"hashcat"}, Description: "GPU-accelerated password hash cracker"},
	{Key: "msfconsole", Binaries: []string{"msfconsole"}, Description: "Metasploit console (run via shell_open)"},
	{Key: "searchsploit", Binaries: []string{"searchsploit"}, Description: "Exploit-DB local exploit search utility"},
	{Key: "netexec", Binaries: []string{"nxc", "netexec", "crackmapexec"}, Description: "Windows/AD network execution and enumeration tool"},
	{Key: "evil_winrm", Binaries: []string{"evil-winrm"}, Description: "WinRM shell for interactive Windows access"},
	{Key: "impacket", Binaries: []string{"impacket-secretsdump", "secretsdump.py"}, Description: "Impacket Windows protocol attack toolkit"},
	{Key: "linpeas", Binaries: []string{"linpeas"}, Description: "Local Linux privilege-escalation enumerator; transfer/run only through the target foothold"},
	{Key: "pspy", Binaries: []string{"pspy"}, Description: "Unprivileged Linux process monitor for target privilege-escalation reconnaissance"},
	{Key: "smbclient", Binaries: []string{"smbclient"}, Description: "SMB/CIFS client for shares and file access"},
	{Key: "ftp_client", Binaries: []string{"lftp", "ftp", "ncftp"}, Description: "FTP client for file discovery and transfer checks"},
	{Key: "netcat", Binaries: []string{"ncat", "nc"}, Description: "Netcat/ncat TCP/UDP connection and listener tool for shells and pivots"},
	{Key: "tcpdump", Binaries: []string{"tcpdump"}, Description: "Packet capture and network traffic analyzer"},
	{Key: "tshark", Binaries: []string{"tshark"}, Description: "Terminal Wireshark packet analyzer"},
	{Key: "socat", Binaries: []string{"socat"}, Description: "Advanced relay, tunnel, and network debugging tool"},
	{Key: "proxychains4", Binaries: []string{"proxychains4", "proxychains"}, Description: "Force TCP connections through proxy chains"},
	{Key: "chisel", Binaries: []string{"chisel"}, Description: "Fast TCP/UDP tunnel over HTTP with SSH"},
	{Key: "rustscan", Binaries: []string{"rustscan"}, Description: "Fast TCP port scanner that feeds targeted Nmap validation"},
	{Key: "naabu", Binaries: []string{"naabu"}, Description: "Fast SYN/connect port discovery tool with raw-socket capability"},
	{Key: "arp_scan", Binaries: []string{"arp-scan"}, Description: "Local-network ARP host discovery tool with raw-socket capability"},
	{Key: "fping", Binaries: []string{"fping"}, Description: "Efficient ICMP live-host discovery and latency probe"},
	{Key: "netdiscover", Binaries: []string{"netdiscover"}, Description: "Active/passive ARP LAN discovery tool with raw-socket capability"},
	{Key: "nbtscan", Binaries: []string{"nbtscan"}, Description: "NetBIOS name and Windows host enumeration scanner"},
	{Key: "avahi_browse", Binaries: []string{"avahi-browse"}, Description: "mDNS/DNS-SD service discovery browser"},
	{Key: "snmpwalk", Binaries: []string{"snmpwalk"}, Description: "SNMP read-only MIB enumeration client"},
	{Key: "onesixtyone", Binaries: []string{"onesixtyone"}, Description: "Fast SNMP community and host discovery scanner"},
	{Key: "enum4linux_ng", Binaries: []string{"enum4linux-ng"}, Description: "SMB/RPC Windows and Samba enumeration tool"},
	{Key: "smbmap", Binaries: []string{"smbmap"}, Description: "SMB share and permission enumeration tool"},
	{Key: "rpcclient", Binaries: []string{"rpcclient"}, Description: "Microsoft RPC client for read-only SMB/AD enumeration"},
	{Key: "ldapsearch", Binaries: []string{"ldapsearch"}, Description: "LDAP directory search and enumeration client"},
	{Key: "sslscan", Binaries: []string{"sslscan"}, Description: "TLS/SSL cipher, certificate, and protocol scanner"},
	{Key: "tlsx", Binaries: []string{"tlsx"}, Description: "Fast TLS certificate, cipher, and protocol probe"},
	{Key: "hping3", Binaries: []string{"hping3"}, Description: "Packet crafting and network testing tool with raw-socket capability"},
	{Key: "bettercap", Binaries: []string{"bettercap"}, Description: "Network attack and monitoring framework; use only on in-scope targets"},
	{Key: "dumpcap", Binaries: []string{"dumpcap"}, Description: "Wireshark capture engine with packet-capture capability"},
	{Key: "mitmproxy", Binaries: []string{"mitmproxy"}, Description: "Interactive HTTP/TLS interception proxy for traffic inspection"},
	{Key: "gau", Binaries: []string{"gau"}, Description: "Fetch known URLs from passive web archives"},
	{Key: "waybackurls", Binaries: []string{"waybackurls"}, Description: "Fetch archived URLs for passive endpoint reconnaissance"},
	{Key: "dirsearch", Binaries: []string{"dirsearch"}, Description: "Web content and directory discovery scanner"},
	{Key: "medusa", Binaries: []string{"medusa"}, Description: "Network service login testing tool; use only on in-scope targets"},
	{Key: "bloodhound_python", Binaries: []string{"bloodhound-python"}, Description: "Active Directory data collector for BloodHound analysis"},
	{Key: "responder", Binaries: []string{"responder"}, Description: "LLMNR/NBT-NS/mDNS poisoning tool; use only on explicitly in-scope targets"},
	{Key: "radare2", Binaries: []string{"radare2"}, Description: "Reverse engineering and binary analysis framework"},
	{Key: "binwalk", Binaries: []string{"binwalk"}, Description: "Firmware and binary image analysis/extraction tool"},
	{Key: "msfvenom", Binaries: []string{"msfvenom"}, Description: "Metasploit payload generator; use only on in-scope targets"},
	{Key: "semgrep", Binaries: []string{"semgrep"}, Description: "Static analysis (SAST) scanner for PHP, JavaScript/TypeScript, Python, and Go source auditing"},
	{Key: "arjun", Binaries: []string{"arjun"}, Description: "HTTP parameter discovery tool for uncovering hidden query/body parameters"},
	{Key: "kiterunner", Binaries: []string{"kiterunner", "kr"}, Description: "Context-aware REST/API route brute-forcing and discovery tool"},
	{Key: "wfuzz", Binaries: []string{"wfuzz"}, Description: `Flexible web application fuzzer (use -p "$HTTP_PROXY")`},
	{Key: "commix", Binaries: []string{"commix"}, Description: `Automated OS command injection tester (use --batch --proxy="$HTTP_PROXY")`},
	{Key: "xsstrike", Binaries: []string{"xsstrike"}, Description: "XSS detection and payload analysis tool for web parameters"},
	{Key: "gitleaks", Binaries: []string{"gitleaks"}, Description: "Source-tree and git-history secret/credential scanner"},
	{Key: "trufflehog", Binaries: []string{"trufflehog"}, Description: "Filesystem and repository secret/token scanner"},
	{Key: "trivy", Binaries: []string{"trivy"}, Description: "Dependency, SBOM, IaC, and container vulnerability scanner"},
	{Key: "testssl", Binaries: []string{"testssl", "testssl.sh"}, Description: "Comprehensive TLS/SSL cipher, protocol, and vulnerability tester"},
	{Key: "sslyze", Binaries: []string{"sslyze"}, Description: "Fast TLS/SSL configuration and certificate analyzer"},
}

func DetectCoreTools(lookPath func(string) (string, error)) []DetectedCoreTool {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	out := []DetectedCoreTool{}
	for _, spec := range CoreTools {
		for _, bin := range spec.Binaries {
			path, err := lookPath(bin)
			if err != nil || strings.TrimSpace(path) == "" {
				continue
			}
			desc := spec.Description
			if bin != spec.Key {
				desc = strings.TrimSuffix(desc, ".") + " (command: " + bin + ")"
			}
			out = append(out, DetectedCoreTool{Key: spec.Key, Binary: bin, Path: path, Description: desc})
			break
		}
	}
	return out
}
