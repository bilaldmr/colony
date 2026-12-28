using Microsoft.AspNetCore.Builder;
using Microsoft.AspNetCore.Hosting;
using Microsoft.AspNetCore.Http;
using Microsoft.Extensions.Caching.Memory;
using Microsoft.Extensions.DependencyInjection;
using Microsoft.Extensions.DependencyInjection.Extensions;

namespace Colony;

/// <summary>
/// Picks the site of each request from its host: 404 for an unknown host,
/// 503 when the registry is down, 200 on /_colony/health before any lookup.
/// Lookups are cached for 30 seconds, unknown hosts too.
/// </summary>
public sealed class ColonyMiddleware(
    RequestDelegate next,
    ColonyOptions options,
    Registry registry,
    IMemoryCache cache,
    IWebHostEnvironment env
)
{
    /// <summary>Serves or rejects one request.</summary>
    public async Task InvokeAsync(HttpContext context)
    {
        ArgumentNullException.ThrowIfNull(context);
        if (context.Request.Path == "/_colony/health")
        {
            await TextAsync(context, StatusCodes.Status200OK, "ok\n");
            return;
        }
        var host = Hosts.Normalize(context.Request.Host.Host);
        var name = "";
        if (host.Length > 0 && !cache.TryGetValue("colony:" + host, out name))
        {
            try
            {
                name = await registry.LookupAsync(host, false, context.RequestAborted) ?? "";
            }
            catch (RegistryUnavailableException)
            {
                await TextAsync(context, StatusCodes.Status503ServiceUnavailable, "Registry unavailable.\n");
                return;
            }
            // The "not found" marker is the empty string.
            cache.Set("colony:" + host, name, TimeSpan.FromSeconds(30));
        }
        if (string.IsNullOrEmpty(name))
        {
            await TextAsync(context, StatusCodes.Status404NotFound, "Unknown site.\n");
            return;
        }
        // Traefik terminates TLS and talks HTTP to the container: believe its
        // X-Forwarded-Proto from private addresses only.
        if (
            context.Request.Headers["X-Forwarded-Proto"] == "https"
            && Hosts.IsPrivate(context.Connection.RemoteIpAddress)
        )
        {
            context.Request.Scheme = "https";
        }
        context.Features.Set(
            ColonySite.Create(options, name, host, env.WebRootPath ?? Path.Join(env.ContentRootPath, "wwwroot"))
        );
        await next(context);
    }

    private static Task TextAsync(HttpContext context, int status, string body)
    {
        context.Response.StatusCode = status;
        context.Response.ContentType = "text/plain";
        return context.Response.WriteAsync(body, context.RequestAborted);
    }
}

/// <summary>Wiring for an ASP.NET Core application.</summary>
public static class ColonyExtensions
{
    /// <summary>Adds the Colony options (from the environment unless given), the registry and a memory cache.</summary>
    public static IServiceCollection AddColony(this IServiceCollection services, ColonyOptions? options = null)
    {
        services.TryAddSingleton(options ?? ColonyOptions.FromEnvironment());
        services.TryAddSingleton<Registry>();
        return services.AddMemoryCache();
    }

    /// <summary>
    /// Picks the site of each request (<see cref="ColonyMiddleware"/>); put it first, before static files.
    /// </summary>
    public static IApplicationBuilder UseColony(this IApplicationBuilder app) => app.UseMiddleware<ColonyMiddleware>();

    /// <summary>The site of this request.</summary>
    /// <exception cref="ColonyException">UseColony did not run.</exception>
    public static ColonySite GetColonySite(this HttpContext context)
    {
        ArgumentNullException.ThrowIfNull(context);
        return context.Features.Get<ColonySite>()
            ?? throw new ColonyException("No Colony site: UseColony must run first.");
    }
}
