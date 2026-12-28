using System.Net;
using System.Text.RegularExpressions;

namespace Colony;

/// <summary>Host names and addresses, as the Colony CLI and drop-ins see them.</summary>
public static partial class Hosts
{
    [GeneratedRegex("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$")]
    private static partial Regex Label();

    [GeneratedRegex(@":\d+$")]
    private static partial Regex Port();

    /// <summary>
    /// Lowercases <paramref name="host"/>, strips :port and a trailing dot;
    /// empty for an invalid DNS name (mirrors kernel.NormalizeHost).
    /// </summary>
    [System.Diagnostics.CodeAnalysis.SuppressMessage(
        "Globalization",
        "CA1308",
        Justification = "DNS names are compared in lowercase."
    )]
    public static string Normalize(string? host)
    {
        var h = Port().Replace((host ?? "").Trim().ToLowerInvariant(), "");
        if (h.EndsWith('.', StringComparison.Ordinal))
        {
            h = h[..^1];
        }
        return h.Length is > 0 and <= 253 && h.Split('.').All(l => Label().IsMatch(l)) ? h : "";
    }

    /// <summary>
    /// Whether <paramref name="ip"/> is loopback or private: Traefik reaches the container over the cluster network.
    /// </summary>
    public static bool IsPrivate(IPAddress? ip)
    {
        if (ip is null)
        {
            return false;
        }
        if (ip.IsIPv4MappedToIPv6)
        {
            ip = ip.MapToIPv4();
        }
        if (IPAddress.IsLoopback(ip) || ip.IsIPv6UniqueLocal)
        {
            return true;
        }
        var b = ip.GetAddressBytes();
        return b.Length == 4
            && (b[0] == 10 || (b[0] == 172 && b[1] is >= 16 and <= 31) || (b[0] == 192 && b[1] == 168));
    }
}
