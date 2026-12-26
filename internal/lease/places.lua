-- Places for work in progress.
--
-- KEYS: the holders, by the end of their places, and the latest number.
-- ARGV: what to do, the name of the holder, and to take or renew: the time of
-- a place in microseconds, how many there are.
--
-- take returns {1, number, places left}, or {0, microseconds until the first
-- place ends, 0}. renew and free return {1} or {0}.
local holders, latest = KEYS[1], KEYS[2]
local what, name = ARGV[1], ARGV[2]
if what == 'free' then return {redis.call('ZREM', holders, name)} end

local t = redis.call('TIME')
local now = t[1] * 1000000 + t[2]
local last, most = tonumber(ARGV[3]), tonumber(ARGV[4])
local function text(n) return string.format('%.0f', n) end
local function hold()
  redis.call('ZADD', holders, text(now + last), name)
  -- As long as the last of them, also if the time was longer before.
  local ends = tonumber(redis.call('ZREVRANGE', holders, 0, 0, 'WITHSCORES')[2])
  redis.call('PEXPIRE', holders, text(math.ceil((ends - now) / 1000) + 1000))
end

redis.call('ZREMRANGEBYSCORE', holders, '-inf', text(now))
local mine = redis.call('ZSCORE', holders, name)
if what == 'renew' then
  if not mine then return {0} end
  hold()
  return {1}
end
local taken = redis.call('ZCARD', holders)
if not mine then
  if taken >= most then
    local first = redis.call('ZRANGE', holders, 0, 0, 'WITHSCORES')
    return {0, tonumber(first[2]) - now, 0}
  end
  hold()
  taken = taken + 1
end
-- The time makes it larger than any number that Redis has lost.
local number = math.max(tonumber(redis.call('GET', latest) or '0') + 1, now)
redis.call('SET', latest, text(number), 'PX', 86400000)
return {1, number, most - taken}
