package analytics

import (
	"context"
	"net"
	"net/netip"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
)

// LookupCountry 仅查询启动装配的离线数据库；无库或无命中返回ZZ。
func LookupCountry(ctx context.Context, op OperationContext, in LookupCountryInput) (_ LookupCountryResult, caught error) {
	defer try.Return(&caught)
	rt, err := runtimeFrom(ctx, op)
	try.Check(err)
	if rt.GeoIP == nil {
		return LookupCountryResult{CountryCode: "ZZ"}, nil
	}
	addr, err := trustedPeer(in.PeerAddress)
	try.Check(err)
	var record struct {
		Country struct {
			ISOCode string `maxminddb:"iso_code"`
		} `maxminddb:"country"`
	}
	err = rt.GeoIP.Lookup(net.IP(addr.AsSlice()), &record)
	try.RejectIf(err != nil, platform.CodeDependencyUnavailable, true, "离线国家数据库不可读")
	code := record.Country.ISOCode
	if len(code) != 2 || code[0] < 'A' || code[0] > 'Z' || code[1] < 'A' || code[1] > 'Z' {
		code = "ZZ"
	}
	return LookupCountryResult{CountryCode: code}, nil
}

func trustedPeer(peer string) (netip.Addr, error) {
	addr, err := netip.ParseAddr(peer)
	if err != nil || addr.Zone() != "" {
		return netip.Addr{}, platform.NewError(platform.CodeValidation, false, "可信连接地址必须为规范IP")
	}
	return addr.Unmap(), nil
}
