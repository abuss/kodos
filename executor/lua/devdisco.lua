-- devdisco.lua — target-disk discovery for `kodos install` (#93).
-- arg = config entry + layers (absolute paths). Loads the FULL config
-- tree (required modules included) and prints the single distinct
-- storage device it declares. Prints nothing when there is none or
-- more than one (ambiguous): the caller then falls back to the
-- top-level text grep and finally demands --device. Parsing beats
-- grepping: commented-out "/dev/..." lines can never misfire.
local resolve = require("resolve")
local ok, conf = pcall(resolve.load, arg)
if not ok then return end
local seen, dev = {}, nil
for _, d in pairs((conf.storage or {}).devices or {}) do
    if type(d) == "table" and type(d.device) == "string" and d.device ~= "" then
        if not seen[d.device] then
            if dev ~= nil and dev ~= d.device then return end -- ambiguous
            seen[d.device], dev = true, d.device
        end
    end
end
if dev then io.write(dev) end