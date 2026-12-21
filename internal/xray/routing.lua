-- Only FakeDNS may supply a domain. Packet rules have already selected a
-- port in nftables, so no additional DNS lookup or TLS sniffing is needed.
local function matches(m, domain)
    if m[1][domain] then return true end
    for _, v in ipairs(m[2]) do
        if string.find(domain, v, 1, true) then return true end
    end
    for _, v in ipairs(m[3]) do
        if string.sub(domain, 1, #v) == v then return true end
    end
    for _, v in ipairs(m[4]) do
        if string.sub(domain, -#v) == v then return true end
    end
    return false
end

local function choose(ctx, inbound, sourcePort, targetPort, localPort, domain)
    if dns[inbound] then return dns[inbound] end
    if not ports[inbound] then return "blocked" end
    local sources = ctx:GetSourceIPs()
    local src = sources and #sources > 0 and sources[1]:String() or ""
    if domain == "" then
        -- A stale FakeIP with no reverse mapping must not reach the proxy.
        if fake and fake:AnyMatch(ctx:GetTargetIPs()) then return "blocked" end
        return clients[src] or ports[inbound]
    end
    if clients[src] then return clients[src] end
    domain = string.gsub(domain, "%.*$", "")
    for _, rule in ipairs(rules) do
        if (rule.src == "" or rule.src == src)
           and matches(rule.include, domain) and not matches(rule.exclude, domain) then
            return rule.tag
        end
    end
    return "blocked"
end

local router = require("xray.router")
function HandleRoute(...)
    local tag = choose(...)
    -- A priority pool may select a subscription balancer.
    for i = 1, 2 do
        local members = pools[tag]
        if not members then return tag end
        local member, err = router.PickOutbound(tag)
        if err or not members[member] then return "blocked" end
        tag = member
    end
    return tag
end
