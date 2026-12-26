-- Judges all limits, and counts only if every one of them agrees.
--
-- KEYS: one for each limit, then the record of the request if it has an ID.
-- ARGV: what the request asks for ('' without an ID), cost, 1 if it may create
-- state or 0, how many milliseconds the record lives, and for each limit its algorithm, the number of its arguments,
-- and those.
--
-- Returns {status, allowed, five numbers for each limit, states created}. Status 0 is a new
-- decision, 1 a repeated one, 2 one that was given back meanwhile. {-1, limit,
-- time} asks for the calendar edges around that time. {-2} means that the ID
-- was used for something else, {-3} that it needs new state and may not.
local asks, cost = ARGV[1], tonumber(ARGV[2])
local limits, record = #KEYS, nil
if asks ~= '' then
  record = KEYS[limits]
  limits = limits - 1
  local old = redis.call('GET', record)
  if old then
    local before, status, rest = string.match(old, '^(%S+) (%d) (.*)$')
    if before ~= asks then return {-2} end
    local reply = {tonumber(status)}
    for n in string.gmatch(rest, '%d+') do reply[#reply + 1] = tonumber(n) end
    return reply
  end
end

local created = limits - redis.call('EXISTS', unpack(KEYS, 1, limits))
if created > 0 and ARGV[3] == '0' then return {-3} end

local position, all, finish = 5, true, {}
for i = 1, limits do
  local name, size = ARGV[position], tonumber(ARGV[position + 1])
  local args = {}
  for j = 1, size do args[j] = tonumber(ARGV[position + 1 + j]) end
  position = position + 2 + size
  local allowed, done = count[name](KEYS[i], cost, unpack(args))
  if allowed == nil then return {-1, i, done} end
  all = all and allowed
  finish[i] = done
end

local reply = {0, all and 1 or 0}
for i = 1, limits do
  for _, n in ipairs(finish[i](all)) do reply[#reply + 1] = n end
end
reply[#reply + 1] = all and created or 0
if record then
  redis.call('SET', record, asks .. ' 1 ' .. text(unpack(reply, 2)), 'PX', ARGV[4])
end
return reply
