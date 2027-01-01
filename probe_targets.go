package main

import (
	"context"
	"errors"
	"net"
	"syscall"
)

// skydevil88/XboxDownload, SpeedTestDataBuilder.cs, XboxCn2-1, Ps-1, Ps-3 and Ps-4.
// Static unsigned targets only. Never follow a redirect or switch authority.
const (
	xboxContentPath = "/public/content/0044aef3-bd7e-4478-8782-6191546dcd9a/f6585e19-765c-49c3-ba77-326c3766e05a/1.0.4.0.60281fce-b9c0-49f6-a2b6-027abad22637/ACBF_1.0.4.0_x64__b6krnev7r9sf8"
	psGS2Path       = "/gs2/appkgo/prod/CUSA03962_00/4/f_526a2fab32d369a8ca6298b59686bf823fa9edfe95acb85bc140c27f810842ce/f/UP0102-CUSA03962_00-BH70000000000001_0.pkg"
	psZeusPath      = "/cdn/UP1004/NPUB31154_00/eISFknCNDxqSsVVywSenkJdhzOIfZjrqKHcuGBHEGvUxQJksdPvRNYbIyWcxFsvH.pkg"
)

func probeTarget(host string) (uri string, seconds int) {
	switch host {
	case benchHost, "assets2.xboxlive.cn", "d1.xboxlive.cn", "d2.xboxlive.cn":
		return testPath, 5
	case "assets1.xboxlive.com", "assets2.xboxlive.com", "d1.xboxlive.com", "d2.xboxlive.com", "xvcf1.xboxlive.com", "xvcf2.xboxlive.com":
		return testPath, 10
	case "dlassets.xboxlive.cn", "dlassets2.xboxlive.cn", "dlassets.xboxlive.com", "dlassets2.xboxlive.com":
		return xboxContentPath, 10
	case psNetworkHost:
		return "/networktest/get_192m", 5
	case "gs2.ww.prod.dl.playstation.net":
		return psGS2Path, 10
	case "zeus.dl.playstation.net":
		return psZeusPath, 10
	default:
		return "", 5 // No known static benchmark. HEAD only.
	}
}

// Keep arbitrary system and upstream messages out of the matrix.
func probeFailure(ctx context.Context, err error, body bool) string {
	var ne net.Error
	if errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, context.Canceled) {
		return "canceled"
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		if body {
			return "body_timeout"
		}
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "dial" {
			return "connect_timeout"
		}
		return "response_timeout"
	}
	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		return "refused"
	case errors.Is(err, syscall.ECONNRESET):
		return "reset"
	case errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTUNREACH):
		return "unreachable"
	case body:
		return "short_read"
	}
	return "no_response"
}

// Indexed by (address * lines + line) * samples + round. Matrix only.
// 32 bytes per attempt on amd64, at most 250000 attempts.
type probeDetail struct {
	Error   string `json:"error,omitempty"`
	Bytes   uint32 `json:"bytes"`
	Elapsed uint32 `json:"ms"`
	TTFB    uint32 `json:"ttfb"`
	Status  uint16 `json:"status"`
	Done    bool   `json:"done"`
}

func detailOf(r nodeProbeResult) probeDetail {
	return probeDetail{Error: r.Error, Bytes: uint32(r.Bytes), Elapsed: uint32(r.ElapsedMs), TTFB: uint32(r.TTFBMs), Status: uint16(r.StatusCode), Done: true}
}

type lineSamples struct{ Download, Response, Failed, Skipped int }
