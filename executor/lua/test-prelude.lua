-- test-prelude.lua — pin #36: config-helper globals must exist in every
-- kodos lua state (lua/prelude.lua runs before the entry script), a
-- dofile'd config must see them, and a config-local helper must shadow
-- them. kodos-only: bare host lua has no prelude.
local k = require("kodos")

for _, name in ipairs({ "base", "flatpak", "aur", "extend" }) do
    assert(rawget(_G, name) ~= nil,
        name .. " global missing: prelude did not run")
    assert(rawget(_G, name) == k[name],
        name .. " global is not kodos." .. name)
end

-- bare use inside a config layer (the apply path dofiles configs)
local f = io.open("_scratch_prelude.lua", "w")
f:write('return { packages = extend(base("a"), aur("b")) }\n')
f:close()
local conf = dofile("_scratch_prelude.lua")
os.remove("_scratch_prelude.lua")
assert(#conf.packages == 2 and conf.packages[1].repo == "base"
    and conf.packages[2].repo == "aur",
    "dofile'd config must see prelude globals")

-- a config that defines its own local helper wins
f = io.open("_scratch_shadow.lua", "w")
f:write('local function base(...) return "mine" end\nreturn { b = base("x") }\n')
f:close()
local shadow = dofile("_scratch_shadow.lua")
os.remove("_scratch_shadow.lua")
assert(shadow.b == "mine", "local helper must shadow the prelude global")

-- the Arch showcase must parse under the prelude and stay Arch+AUR
local odin = dofile("../../example/odin/configuration.lua")
assert(odin.repos.base.type == "arch" and odin.repos.aur.type == "aur",
    "example/odin showcase must stay Arch+AUR")

print("PASS: config prelude globals")
