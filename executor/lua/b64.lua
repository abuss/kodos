-- b64.lua — minimal base64 encoder. Binary `files` src payloads must travel
-- the IR/user JSON transports, which are text-only (Go's JSON decoder
-- replaces invalid UTF-8 with U+FFFD); base64 is plain ASCII and survives.
local CH = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
local M = {}

function M.encode(s)
    local parts = {}
    for i = 1, #s, 3 do
        local a, b, c = s:byte(i, i + 2)
        local v = a * 65536 + (b or 0) * 256 + (c or 0)
        local d = {
            math.floor(v / 262144),
            math.floor(v / 4096) % 64,
            math.floor(v / 64) % 64,
            v % 64,
        }
        local len = c and 4 or (b and 3 or 2)
        local t = {}
        for j = 1, len do t[j] = CH:sub(d[j] + 1, d[j] + 1) end
        parts[#parts + 1] = table.concat(t) .. string.rep("=", 4 - len)
    end
    return table.concat(parts)
end

return M
