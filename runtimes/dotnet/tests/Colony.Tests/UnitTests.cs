using System.Net;
using System.Security.Cryptography;
using System.Text;

namespace Colony.Tests;

[Collection<ProcessEnvironment>]
public sealed class OptionsTests
{
    [Fact]
    public void FromEnvironment()
    {
        var env = new Dictionary<string, string>
        {
            ["COLONY_CODEBASE"] = "cb",
            ["COLONY_DB_HOST"] = "h",
            ["COLONY_DB_PORT"] = "7",
            ["COLONY_DB_DRIVER"] = "pgsql",
            ["COLONY_DB_CA"] = "/ca",
            ["COLONY_SECRETS_DIR"] = "/s",
            ["COLONY_TEMP_DIR"] = "/t",
        };
        Assert.Equal(
            new ColonyOptions
            {
                Codebase = "cb",
                DbHost = "h",
                DbPort = 7,
                Postgres = true,
                DbCa = "/ca",
                SecretsDir = "/s",
                TempDir = "/t",
            },
            ColonyOptions.FromEnvironment(env.GetValueOrDefault)
        );
        Assert.Equal(
            new ColonyOptions { Codebase = "cb", DbPort = 3306 },
            ColonyOptions.FromEnvironment(n => n == "COLONY_CODEBASE" ? "cb" : "")
        );
        Assert.Equal(
            5432,
            ColonyOptions
                .FromEnvironment(n =>
                    n switch
                    {
                        "COLONY_CODEBASE" => "cb",
                        "COLONY_DB_DRIVER" => "pgsql",
                        _ => null,
                    }
                )
                .DbPort
        );
        Assert.Throws<ColonyException>(() => ColonyOptions.FromEnvironment(_ => null));
        Environment.SetEnvironmentVariable("COLONY_CODEBASE", "envcb");
        Assert.Equal("envcb", ColonyOptions.FromEnvironment().Codebase);
        Environment.SetEnvironmentVariable("COLONY_CODEBASE", null);
    }

    [Fact]
    public void Secrets()
    {
        using var s = new Secrets();
        var o = s.Options();
        Assert.Equal("db-pass", o.Secret("colony_cb_cb_db"));
        s.Write("empty", "\n");
        Assert.Throws<ColonyException>(() => o.Secret("empty"));
        Assert.Throws<ColonyException>(() => o.Secret("missing"));

        Assert.Null(o.AppSecret("a", "KEY"));
        s.Write("colony_app._.KEY", "all");
        Assert.Equal("all", o.AppSecret("a", "KEY"));
        s.Write("colony_app.a.KEY", "mine\n");
        Assert.Equal("mine\n", o.AppSecret("a", "KEY"));
    }

    [Fact]
    public void Exceptions()
    {
        Assert.NotNull(new ColonyException().Message);
        Assert.Equal("x", new ColonyException("x", new InvalidOperationException()).Message);
        Assert.Equal("Registry unavailable.", new RegistryUnavailableException().Message);
        Assert.Equal("x", new RegistryUnavailableException("x").Message);
    }
}

public sealed class HostsTests
{
    [Theory]
    [InlineData(" Example.COM.:8080 ", "example.com")]
    [InlineData("a-b.c", "a-b.c")]
    [InlineData("-a.com", "")]
    [InlineData("a..com", "")]
    [InlineData("a_b.com", "")]
    [InlineData("", "")]
    [InlineData(null, "")]
    public void Normalize(string? host, string want) => Assert.Equal(want, Hosts.Normalize(host));

    [Fact]
    public void NormalizeTooLong() =>
        Assert.Equal("", Hosts.Normalize(string.Join('.', Enumerable.Repeat(new string('a', 60), 5))));

    [Theory]
    [InlineData("10.1.2.3", true)]
    [InlineData("172.16.0.1", true)]
    [InlineData("172.31.255.1", true)]
    [InlineData("172.32.0.1", false)]
    [InlineData("172.15.0.1", false)]
    [InlineData("192.168.1.1", true)]
    [InlineData("192.169.1.1", false)]
    [InlineData("127.0.0.1", true)]
    [InlineData("::1", true)]
    [InlineData("fd00::1", true)]
    [InlineData("::ffff:10.0.0.1", true)]
    [InlineData("8.8.8.8", false)]
    [InlineData("2001:db8::1", false)]
    public void IsPrivate(string ip, bool want) => Assert.Equal(want, Hosts.IsPrivate(IPAddress.Parse(ip)));

    [Fact]
    public void IsPrivateNull() => Assert.False(Hosts.IsPrivate(null));
}

public sealed class SiteTests
{
    [Fact]
    public void Create()
    {
        using var s = new Secrets();
        var site = ColonySite.Create(
            s.Options() with
            {
                TempDir = "/tmp/colony",
            },
            "my-site",
            "a.example.com",
            "/app/wwwroot"
        );
        Assert.Equal("my-site", site.Name);
        Assert.Equal("a.example.com", site.Host);
        Assert.False(site.Postgres);
        Assert.Contains("Database=site_my_site", site.ConnectionString, StringComparison.Ordinal);
        Assert.Contains("User ID=cb_cb", site.ConnectionString, StringComparison.Ordinal);
        Assert.Contains("Password=db-pass", site.ConnectionString, StringComparison.Ordinal);
        Assert.Equal("/app/wwwroot/files/my-site", site.FilesPath);
        Assert.Equal("/var/www/private/my-site", site.PrivatePath);
        Assert.Equal("/tmp/colony/my-site", site.TempPath);
        Assert.Equal(SHA256.HashData(Encoding.UTF8.GetBytes("salt\0my-site")), site.Key.ToArray());

        var pg = ColonySite.Create(s.Options(postgres: true, ca: "/ca.pem"), "b", "b.ex", "/w");
        Assert.True(pg.Postgres);
        Assert.Contains("Database=site_b", pg.ConnectionString, StringComparison.Ordinal);
        Assert.Contains("SSL Mode=VerifyFull", pg.ConnectionString, StringComparison.Ordinal);
        Assert.Contains("Root Certificate=/ca.pem", pg.ConnectionString, StringComparison.Ordinal);
        Assert.StartsWith(Path.GetTempPath(), pg.TempPath, StringComparison.Ordinal);

        Assert.Contains(
            "SSL Mode=VerifyFull",
            ColonySite.Create(s.Options(ca: "/ca.pem"), "c", "c.ex", "/w").ConnectionString,
            StringComparison.Ordinal
        );
        Assert.Contains(
            "SSL Mode=Prefer",
            ColonySite.Create(s.Options(postgres: true), "c", "c.ex", "/w").ConnectionString,
            StringComparison.Ordinal
        );
        Assert.Throws<ColonyException>(() =>
            ColonySite.Create(s.Options() with { Codebase = "other" }, "c", "c.ex", "/w")
        );
        Assert.Throws<ArgumentNullException>(() => ColonySite.Create(null!, "c", "c.ex", "/w"));
        Assert.Throws<ArgumentNullException>(() => ColonySite.Create(s.Options(), null!, "c.ex", "/w"));
    }
}
