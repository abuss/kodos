-- debindex.lua — Debian Packages (deb) index parse + dependency closure:
-- the deb counterpart of alpm.lua (arch) / lockfile.lua's apk reading. Pure
-- data (no popen/os.execute): runs under lua and gopher-lua alike.
-- Packages format: RFC822-ish stanzas separated by blank lines; "Key: value"
-- lines, continuation lines indented (only Description spans lines — it is
-- not consumed here). Version comparison follows dpkg's version.c semantics
-- (Debian policy §5.6.12).
local M = {}

function M.is_deb_packages(text)
    local function starts_line(t, prefix)
        return t:sub(1, #prefix) == prefix
            or t:find("\n" .. prefix, 1, true) ~= nil
    end
    return starts_line(text, "Package: ") and starts_line(text, "Filename: ")
end

-- ====== dpkg version comparison ======

local function split_version(v)
    -- [epoch:]upstream[-revision]; epoch defaults to 0, revision to "".
    -- The revision is everything after the LAST hyphen.
    local epoch, rest = "0", v
    local colon = v:find(":", 1, true)
    if colon then
        epoch = v:sub(1, colon - 1)
        rest = v:sub(colon + 1)
    end
    local revision = ""
    local dash
    for k = #rest, 1, -1 do
        if rest:sub(k, k) == "-" then dash = k break end
    end
    if dash then
        revision = rest:sub(dash)
        rest = rest:sub(1, dash - 1)
    end
    return epoch, rest, revision
end

local function is_dig(c) return c >= "0" and c <= "9" end

local function order(c)
    -- dpkg 1.23.7 lib/dpkg/version.c order(): digits the 0 sentinel,
    -- letters by ASCII, '~' -1, everything else code+256 — so all letters
    -- sort earlier than all non-letters. End-of-string is 0.
    if is_dig(c) then return 0 end
    if (c >= "A" and c <= "Z") or (c >= "a" and c <= "z") then return c:byte() end
    if c == "~" then return -1 end
    if c ~= "" then return c:byte() + 256 end
    return 0
end

local function compare_part(a, b)
    -- dpkg 1.23.7 lib/dpkg/version.c verrevcmp, ported verbatim: repeat
    -- { non-digit prefixes compared via order(); then leading zeros
    -- skipped and digit runs compared numerically } until a difference or
    -- both exhausted. Digit-vs-end-of-string resolves only through the
    -- zero-skip (an all-zero run equals exhaustion); a nonzero run makes
    -- the side holding digits greater.
    local i, j = 1, 1
    local function at(s, k) return k <= #s and s:sub(k, k) or "" end
    while at(a, i) ~= "" or at(b, j) ~= "" do
        while (at(a, i) ~= "" and not is_dig(at(a, i)))
            or (at(b, j) ~= "" and not is_dig(at(b, j))) do
            local oa, ob = order(at(a, i)), order(at(b, j))
            if oa ~= ob then return (oa < ob) and -1 or 1 end
            i, j = i + 1, j + 1
        end
        while at(a, i) == "0" do i = i + 1 end
        while at(b, j) == "0" do j = j + 1 end
        local first_diff = 0
        while is_dig(at(a, i)) and is_dig(at(b, j)) do
            if first_diff == 0 then
                first_diff = at(a, i):byte() - at(b, j):byte()
            end
            i, j = i + 1, j + 1
        end
        if is_dig(at(a, i)) then return 1 end
        if is_dig(at(b, j)) then return -1 end
        if first_diff ~= 0 then return (first_diff < 0) and -1 or 1 end
    end
    return 0
end

function M.compare(v1, v2)
    local e1, u1, r1 = split_version(v1)
    local e2, u2, r2 = split_version(v2)
    local n1, n2 = tonumber(e1) or 0, tonumber(e2) or 0
    if n1 ~= n2 then return (n1 < n2) and -1 or 1 end
    local c = compare_part(u1, u2)
    if c ~= 0 then return c end
    return compare_part(r1, r2)
end

-- ====== dependency clause parse ======

local function parse_alt(s)
    -- one alternative: "name (>= 1.0) (<< 2)" or "perl:any"
    local name = s:match("^%s*([^%s%(]+)")
    local ops = {}
    for op, ver in s:gmatch("%(%s*([<>=]+)%s+([^%)]+)%)") do
        ops[#ops + 1] = { op = op, ver = ver }
    end
    name = name:gsub(":[^:]*$", "") -- strip :any/:amd64 qualifier
    return { name = name, ops = ops }
end

local function parse_deps(s)
    -- field value -> AND of OR-groups: "a (>= 1), b | c" =>
    -- { {a>=1}, {b, c} } (outer = AND groups, inner = alternatives)
    local groups = {}
    for g in (s or ""):gmatch("[^,]+") do
        local alts = {}
        for a in g:gmatch("[^|]+") do
            if a:match("%S") then alts[#alts + 1] = parse_alt(a) end
        end
        groups[#groups + 1] = alts
    end
    return groups
end

-- ====== stanza parse ======

local FIELDS = {
    Package = true, Version = true, Filename = true, SHA256 = true,
    Depends = true, ["Pre-Depends"] = true, Provides = true,
    Conflicts = true, Breaks = true, Replaces = true,
}

function M.parse(text)
    local into = {}
    local stanzas, cur = {}, {}
    for line in (text .. "\n\n"):gmatch("([^\n]*)\n") do
        local c = line:sub(1, 1)
        if line == "" then
            if #cur > 0 then
                stanzas[#stanzas + 1] = cur
                cur = {}
            end
        elseif c ~= " " and c ~= "\t" then
            cur[#cur + 1] = line -- indented continuation lines are skipped
        end
    end
    if #cur > 0 then stanzas[#stanzas + 1] = cur end
    for _, lines in ipairs(stanzas) do
        local f = {}
        for _, line in ipairs(lines) do
            local key, value = line:match("^([%w%-]+):%s*(.*)$")
            if key and FIELDS[key] then f[key] = value end
        end
        if f.Package then
            into[f.Package] = {
                name = f.Package,
                version = f.Version,
                checksum = f.SHA256,
                filename = f.Filename,
                depends = parse_deps(f.Depends),
                pre_depends = parse_deps(f["Pre-Depends"]),
                provides = parse_deps(f.Provides),
                conflicts = parse_deps(f.Conflicts),
                breaks = parse_deps(f.Breaks),
                replaces = parse_deps(f.Replaces),
            }
        end
    end
    return into
end

-- ====== closure ======

local function op_satisfied(op, ver, have)
    -- dpkg clause operators (policy §7.1): << strictly below, >> strictly
    -- above, = equal, >= at-or-above, <= at-or-below; the deprecated
    -- single-char < > are earlier/later-or-equal (<= and >=).
    local c = M.compare(have, ver)
    if op == "<<" then return c < 0 end
    if op == "<" then return c <= 0 end
    if op == "<=" then return c <= 0 end
    if op == "=" then return c == 0 end
    if op == ">=" then return c >= 0 end
    if op == ">>" then return c > 0 end
    if op == ">" then return c >= 0 end
    error("unknown version operator " .. tostring(op), 0)
end

local function ops_ok(ops, have)
    for _, o in ipairs(ops) do
        if not op_satisfied(o.op, o.ver, have) then return false end
    end
    return true
end

-- clause_hits(aname, aops, target, tver): does a Conflicts/Breaks clause
-- (name + ops) fire against target (an index record) at version tver — by
-- real name or by a virtual name it provides? Policy §7.5: an UNVERSIONED
-- clause fires against any provider; a VERSIONED clause fires only against
-- a versioned provides entry satisfying it (a bare provides never violates
-- a versioned Conflicts/Breaks).
local function clause_hits(aname, aops, target, tver)
    if aname == target.name and ops_ok(aops, tver) then return true end
    for _, g in ipairs(target.provides) do
        for _, palt in ipairs(g) do
            if palt.name == aname then
                if #aops == 0 then return true end
                if palt.ops[1] and ops_ok(aops, palt.ops[1].ver) then return true end
            end
        end
    end
    return false
end

local function alt_str(alt)
    local s = alt.name
    for _, o in ipairs(alt.ops) do
        s = s .. " (" .. o.op .. " " .. o.ver .. ")"
    end
    return s
end

local function group_str(group)
    local parts = {}
    for _, alt in ipairs(group) do
        parts[#parts + 1] = alt_str(alt)
    end
    return table.concat(parts, " | ")
end

-- resolve_group: one AND-group -> the rec of the sorted-first satisfiable
-- candidate, or nil. Real package wins; a real name whose version fails the
-- constraint falls through to provides, like dpkg does. A versioned dep on
-- a virtual name requires a versioned provides entry that satisfies it; an
-- unversioned dep matches any provides entry.
local function resolve_group(group, index)
    local cands = {}
    for _, alt in ipairs(group) do
        local own = index[alt.name]
        if own and ops_ok(alt.ops, own.version) then
            cands[#cands + 1] = { an = alt.name, rec = own }
        else
            for _, r in pairs(index) do
                for _, g in ipairs(r.provides) do
                    for _, palt in ipairs(g) do
                        if palt.name == alt.name then
                            local have = palt.ops[1] and palt.ops[1].ver
                            local ok
                            if #alt.ops == 0 then ok = true
                            elseif have then ok = ops_ok(alt.ops, have)
                            end
                            if ok then
                                cands[#cands + 1] = { an = alt.name, rec = r }
                            end
                        end
                    end
                end
            end
        end
    end
    if #cands == 0 then return nil end
    table.sort(cands, function(x, y)
        if x.an ~= y.an then return x.an < y.an end
        return x.rec.name < y.rec.name
    end)
    return cands[1].rec
end

local function resolve_request(n, index)
    local own = index[n]
    if own then return own end
    -- virtual request: sorted-first provider that declares it
    local cands = {}
    for _, r in pairs(index) do
        for _, g in ipairs(r.provides) do
            for _, alt in ipairs(g) do
                if alt.name == n then cands[#cands + 1] = r end
            end
        end
    end
    table.sort(cands, function(x, y) return x.name < y.name end)
    return cands[1]
end

-- closure(requests, index): lock every package the requests need. Real
-- names win over provides; versioned deps on virtual names require
-- versioned provides that satisfy; alternatives pick the sorted-first
-- satisfiable candidate; Conflicts/Breaks between locked packages are a
-- hard error; Recommends/Suggests never enter. Cycles terminate on the
-- locked set. Fail closed: every failure path is error().
-- ponytail: provider scan is O(index) per dep; fine for one repo set, index
-- an alias table if DB scans ever get slow.
function M.closure(requests, index)
    local locked, queue = {}, {}

    local function lock(name, rec)
        if locked[name] then return end
        locked[name] = { version = rec.version, checksum = rec.checksum,
            filename = rec.filename }
        for lname, lrec in pairs(index) do
            if lname ~= name and locked[lname] then
                for _, field in ipairs({ "conflicts", "breaks" }) do
                    -- forward: lrec's clauses vs the NEW package (real name
                    -- or a virtual it provides)
                    for _, group in ipairs(lrec[field]) do
                        for _, alt in ipairs(group) do
                            if clause_hits(alt.name, alt.ops, rec, rec.version) then
                                error(lname .. " conflicts with " .. name, 0)
                            end
                        end
                    end
                    -- reverse: rec's clauses vs already-locked packages
                    for _, group in ipairs(rec[field]) do
                        for _, alt in ipairs(group) do
                            for oln, orec in pairs(index) do
                                if oln ~= name and locked[oln]
                                    and clause_hits(alt.name, alt.ops, orec, orec.version) then
                                    error(name .. " conflicts with " .. oln, 0)
                                end
                            end
                        end
                    end
                end
            end
        end
        queue[#queue + 1] = name
    end

    for _, n in ipairs(requests) do
        local rec = resolve_request(n, index)
        if not rec then
            error("package " .. n .. " not found in indexes", 0)
        end
        lock(rec.name, rec)
    end
    local qi = 1
    while qi <= #queue do
        local name = queue[qi]
        qi = qi + 1
        local rec = index[name]
        for _, field in ipairs({ "depends", "pre_depends" }) do
            for _, group in ipairs(rec[field]) do
                local chosen = resolve_group(group, index)
                if not chosen then
                    error("unsatisfied dependency " .. group_str(group)
                        .. " of " .. name, 0)
                end
                lock(chosen.name, chosen)
            end
        end
    end
    return locked
end

return M
