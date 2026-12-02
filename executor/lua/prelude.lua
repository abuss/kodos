-- Config prelude (#36): the config-helper globals every config layer may
-- use bare. A config may shadow any of them with a local definition.
local k = require("kodos")
base, flatpak, aur, extend = k.base, k.flatpak, k.aur, k.extend
