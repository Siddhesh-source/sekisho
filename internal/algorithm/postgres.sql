-- The six algorithms for PostgreSQL. They do the same as the scripts for Redis
-- and are compared with the same models.
--
-- Functions carry a version in their name. Old and new nodes can then share a
-- database during an upgrade. Never change a released function; add another.

CREATE SCHEMA IF NOT EXISTS seki;

CREATE TABLE IF NOT EXISTS seki.state (
  key     text COLLATE "C" PRIMARY KEY,
  numbers bigint[] NOT NULL, -- '{}' is no state
  dies    bigint NOT NULL    -- microseconds since 1970; from then on it equals no state
) WITH (fillfactor = 80);

CREATE TABLE IF NOT EXISTS seki.record (
  key   text COLLATE "C" PRIMARY KEY,
  asks  text NOT NULL,
  reply bigint[] NOT NULL,
  dies  bigint NOT NULL
);

-- This kind of index does not make updates of a row more expensive.
CREATE INDEX IF NOT EXISTS state_dies ON seki.state USING brin (dies);
CREATE INDEX IF NOT EXISTS record_dies ON seki.record USING brin (dies);

CREATE OR REPLACE FUNCTION seki.up_1(a bigint, b bigint) RETURNS bigint
LANGUAGE sql IMMUTABLE PARALLEL SAFE RETURN (a + b - 1) / b;

-- The start of a fixed window, or null if the caller's edges do not reach.
CREATE OR REPLACE FUNCTION seki.window_1(at bigint, a bigint[], OUT start bigint, OUT finish bigint)
LANGUAGE plpgsql IMMUTABLE AS $$
BEGIN
  IF a[2] > 0 THEN
    start := at - mod(at - a[3], a[2]);
    IF start > at THEN start := start - a[2]; END IF;
    finish := start + a[2];
    RETURN;
  END IF;
  FOR i IN 4 .. cardinality(a) - 1 LOOP
    IF a[i] <= at AND at < a[i + 1] THEN
      start := a[i];
      finish := a[i + 1];
    END IF;
  END LOOP;
END $$;

-- Judges one limit and changes nothing. n is its state, a are its arguments,
-- and now is the clock. The answer is for a request that is not counted;
-- after, after_remaining and after_reset are for one that is.
CREATE OR REPLACE FUNCTION seki.judge_1(
  kind text, n bigint[], a bigint[], cost bigint, now bigint,
  OUT fits boolean, OUT at bigint, OUT remaining bigint, OUT retry bigint, OUT reset bigint,
  OUT after bigint[], OUT after_remaining bigint, OUT after_reset bigint)
LANGUAGE plpgsql IMMUTABLE AS $$
DECLARE
  fresh boolean := cardinality(n) = 0;
  start bigint; finish bigint; held bigint;
  whole bigint; parts bigint; need bigint; number bigint;
  current bigint; newest bigint; used bigint := 0; free bigint;
  ends bigint; last bigint;
BEGIN
  CASE kind
  WHEN 'gcra' THEN -- a: interval, tolerance. n: theoretical arrival time
    at := now;
    start := CASE WHEN fresh THEN now ELSE greatest(n[1], now) END;
    finish := start + a[1] * cost;
    fits := finish - now <= a[2];
    retry := finish - a[2] - now;
    remaining := CASE WHEN a[2] >= start - now THEN (a[2] - (start - now)) / a[1] ELSE 0 END;
    reset := start - now;
    after := ARRAY[finish];
    after_remaining := (a[2] - (finish - now)) / a[1];
    after_reset := finish - now;

  WHEN 'fixed_window' THEN -- a: limit, length, offset, edges. n: start, what it holds
    at := CASE WHEN fresh THEN now ELSE greatest(now, n[1]) END;
    SELECT w.start, w.finish INTO start, finish FROM seki.window_1(at, a) w;
    IF start IS NULL THEN RETURN; END IF; -- fits stays null: other edges are needed
    held := CASE WHEN NOT fresh AND n[1] = start THEN n[2] ELSE 0 END;
    fits := held + cost <= a[1];
    retry := finish - now;
    remaining := a[1] - held;
    reset := CASE WHEN held > 0 THEN finish - now ELSE 0 END;
    after := ARRAY[start, held + cost];
    after_remaining := a[1] - held - cost;
    after_reset := finish - now;

  WHEN 'token_bucket', 'leaky_bucket' THEN -- a: parts each microsecond, parts of a token, burst. n: parts, time, parts of a token
    whole := a[3] * a[2];
    need := cost * a[2];
    IF fresh THEN
      parts := CASE kind WHEN 'token_bucket' THEN whole ELSE 0 END;
      at := now;
    ELSE
      parts := n[1];
      at := greatest(now, n[2]);
      IF n[3] <> a[2] THEN -- the rate has changed: the same in new parts, never in favour of the caller
        number := parts / n[3];
        IF number >= a[3] THEN
          parts := whole;
        ELSIF kind = 'token_bucket' THEN
          parts := number * a[2] + greatest(0, floor((parts - number * n[3])::float8 / n[3]::float8 * a[2]::float8)::bigint - 1);
        ELSE
          parts := number * a[2] + ceil((parts - number * n[3])::float8 / n[3]::float8 * a[2]::float8)::bigint + 1;
        END IF;
      END IF;
      held := least(at - n[2], seki.up_1(whole, a[1])) * a[1]; -- what time has returned
      parts := least(parts, whole);
      parts := CASE kind WHEN 'token_bucket' THEN least(whole, parts + held) ELSE greatest(0, parts - held) END;
    END IF;
    free := CASE kind WHEN 'token_bucket' THEN parts ELSE whole - parts END;
    fits := need <= free;
    retry := seki.up_1(need - free, a[1]) + at - now;
    remaining := free / a[2];
    reset := CASE WHEN free < whole THEN seki.up_1(whole - free, a[1]) + at - now ELSE 0 END;
    after := ARRAY[CASE kind WHEN 'token_bucket' THEN parts - need ELSE parts + need END, at, a[2]];
    after_remaining := (free - need) / a[2];
    after_reset := seki.up_1(whole - free + need, a[1]) + at - now;

  WHEN 'sliding_window_counter' THEN -- a: limit, length, slot. n: latest time, its slot, older slots
    at := CASE WHEN fresh THEN now ELSE greatest(now, n[1]) END;
    current := at / a[3];
    newest := CASE WHEN fresh THEN current ELSE n[1] / a[3] END;
    after := ARRAY[at, 0];
    reset := 0;
    FOR i IN 2 .. cardinality(n) LOOP
      number := newest - (i - 2);
      ends := (number + 1) * a[3] - 1 + a[2]; -- when it has left the window
      IF n[i] > 0 AND ends > at THEN
        WHILE cardinality(after) < current - number + 2 LOOP after := after || 0::bigint; END LOOP;
        after[current - number + 2] := n[i];
        used := used + n[i];
        IF reset = 0 THEN reset := ends - now; END IF;
      END IF;
    END LOOP;
    fits := used + cost <= a[1];
    remaining := a[1] - used;
    IF NOT fits THEN
      free := used;
      FOR i IN REVERSE cardinality(after) .. 2 LOOP
        free := free - after[i];
        IF free + cost <= a[1] THEN
          retry := (current - (i - 2) + 1) * a[3] - 1 + a[2] - now;
          EXIT;
        END IF;
      END LOOP;
    END IF;
    after[2] := after[2] + cost;
    after_remaining := a[1] - used - cost;
    after_reset := (current + 1) * a[3] - 1 + a[2] - now;

  WHEN 'sliding_window_log' THEN -- a: limit, length. n: time and cost of each request, oldest first
    at := CASE WHEN fresh THEN now ELSE greatest(now, n[cardinality(n) - 1]) END;
    start := 1; -- the first that still counts
    FOR i IN 1 .. cardinality(n) BY 2 LOOP
      IF n[i] <= at - a[2] THEN start := i + 2; ELSE used := used + n[i + 1]; END IF;
    END LOOP;
    last := CASE WHEN start < cardinality(n) THEN n[cardinality(n) - 1] END;
    fits := used + cost <= a[1];
    remaining := a[1] - used;
    reset := CASE WHEN used > 0 THEN last + a[2] - now ELSE 0 END;
    IF NOT fits THEN
      free := used;
      FOR i IN start .. cardinality(n) BY 2 LOOP
        free := free - n[i + 1];
        IF free + cost <= a[1] THEN
          retry := n[i] + a[2] - now;
          EXIT;
        END IF;
      END LOOP;
    END IF;
    after := n[start:] || ARRAY[at, cost];
    after_remaining := a[1] - used - cost;
    after_reset := at + a[2] - now;
  END CASE;

  IF fits THEN retry := 0; END IF;
  remaining := greatest(0, remaining);
  after_remaining := greatest(0, after_remaining);
END $$;

-- What a state becomes when a request that was counted at a time is given
-- back, or null if nothing changes. It returns only what time has not returned
-- already, and only what the state really holds.
CREATE OR REPLACE FUNCTION seki.give_1(kind text, n bigint[], a bigint[], cost bigint, at bigint, now bigint) RETURNS bigint[]
LANGUAGE plpgsql IMMUTABLE AS $$
DECLARE
  back bigint; passed bigint; first int;
  i bigint; -- slots lie far apart after the clock has moved
BEGIN
  IF cardinality(n) = 0 THEN RETURN NULL; END IF;
  CASE kind
  WHEN 'gcra' THEN
    IF now < at THEN RETURN NULL; END IF;
    RETURN ARRAY[n[1] - greatest(0, a[1] * cost - (now - at))];

  WHEN 'fixed_window' THEN
    IF n[1] IS DISTINCT FROM (SELECT w.start FROM seki.window_1(at, a) w) THEN RETURN NULL; END IF;
    RETURN ARRAY[n[1], greatest(0, n[2] - cost)];

  WHEN 'token_bucket', 'leaky_bucket' THEN
    IF n[3] <> a[2] OR n[2] < at THEN RETURN NULL; END IF;
    passed := least(greatest(now, n[2]) - at, seki.up_1(cost * a[2], a[1]));
    back := greatest(0, cost * a[2] - passed * a[1]);
    RETURN ARRAY[CASE kind WHEN 'token_bucket' THEN least(a[3] * a[2], n[1] + back) ELSE greatest(0, n[1] - back) END, n[2], n[3]];

  WHEN 'sliding_window_counter' THEN
    IF n[1] < at THEN RETURN NULL; END IF;
    i := n[1] / a[3] - at / a[3] + 2;
    IF i > cardinality(n) THEN RETURN NULL; END IF;
    n[i] := greatest(0, n[i] - cost);
    RETURN n;

  WHEN 'sliding_window_log' THEN
    FOR j IN 1 .. cardinality(n) BY 2 LOOP
      IF first IS NULL AND n[j] >= at THEN first := j; END IF;
      IF n[j] = at AND n[j + 1] = cost THEN i := j; EXIT; END IF;
    END LOOP;
    IF i IS NULL OR cardinality(n) - first + 1 > 200 THEN RETURN NULL; END IF;
    IF i = cardinality(n) - 1 AND i = first THEN -- the latest time stays known
      n[i + 1] := 0;
      RETURN n;
    END IF;
    RETURN n[:i - 1] || n[i + 2:];
  END CASE;
END $$;

-- Locks the rows of a request, always in the same order, and creates those
-- that are missing.
CREATE OR REPLACE FUNCTION seki.lock_1(keys text[]) RETURNS void
LANGUAGE plpgsql AS $$
DECLARE k text;
BEGIN
  FOR k IN SELECT DISTINCT u COLLATE "C" FROM unnest(keys) u ORDER BY 1 LOOP
    LOOP
      PERFORM 1 FROM seki.state s WHERE s.key = k FOR UPDATE;
      EXIT WHEN FOUND;
      INSERT INTO seki.state VALUES (k, '{}', 0) ON CONFLICT DO NOTHING;
    END LOOP;
  END LOOP;
END $$;

-- Empties states that have expired, so that a clock that goes back does not
-- revive them.
CREATE OR REPLACE FUNCTION seki.forget_1(keys text[], now bigint) RETURNS void
LANGUAGE sql AS $$
  UPDATE seki.state s SET numbers = '{}', dies = 0 WHERE s.key = ANY (keys) AND s.dies <= now AND s.dies > 0
$$;

-- Refuses to work without a second server that confirms each commit.
CREATE OR REPLACE FUNCTION seki.strict_1() RETURNS void
LANGUAGE plpgsql AS $$
BEGIN
  IF current_setting('synchronous_standby_names') = '' OR current_setting('synchronous_commit') NOT IN ('on', 'remote_apply')
     OR current_setting('fsync') <> 'on' THEN
    RAISE EXCEPTION 'commits are not confirmed by a synchronous standby' USING ERRCODE = 'SK001';
  END IF;
END $$;

-- Judges all limits, and counts only if every one of them agrees. Arguments
-- and reply are those of decide.lua. memo is the key of the record, or empty.
-- test_now replaces the clock in a replay; servers pass null.
DROP FUNCTION IF EXISTS seki.decide_1(text, bigint, text, text[], text[], bigint[], int[], boolean, bigint); -- before the first release
CREATE OR REPLACE FUNCTION seki.decide_1(
  asked text, cost bigint, memo text, keys text[], kinds text[], args bigint[], sizes int[], may boolean, keep bigint, test_now bigint) RETURNS bigint[]
LANGUAGE plpgsql AS $$
DECLARE
  now bigint; answer bigint[]; own bigint[]; skip int; held record; j record; old record;
  agreed boolean := true; before bigint; repeated boolean := false; created bigint := 0;
BEGIN
  IF test_now IS NULL THEN PERFORM seki.strict_1(); END IF;
  IF memo <> '' THEN
    LOOP
      SELECT r.asks, r.reply, r.dies INTO old FROM seki.record r WHERE r.key = memo FOR UPDATE;
      EXIT WHEN FOUND;
      INSERT INTO seki.record VALUES (memo, asked, '{}', 0) ON CONFLICT DO NOTHING;
    END LOOP;
  END IF;
  -- Before anything is locked, because that creates what is missing.
  before := coalesce(test_now, (extract(epoch FROM clock_timestamp()) * 1000000)::bigint);
  IF memo <> '' THEN repeated := old.dies > before; END IF;
  IF NOT may AND NOT repeated
     AND (SELECT count(*) FROM seki.state s WHERE s.key = ANY (keys) AND s.dies > before) < (SELECT count(DISTINCT u) FROM unnest(keys) u) THEN
    DELETE FROM seki.record r WHERE r.key = memo;
    RETURN ARRAY[-3::bigint];
  END IF;
  PERFORM seki.lock_1(keys);
  -- Only now: waiting for a lock takes time.
  now := coalesce(test_now, (extract(epoch FROM clock_timestamp()) * 1000000)::bigint);
  IF memo <> '' THEN
    IF old.dies > now THEN
      IF old.asks <> asked THEN RETURN ARRAY[-2::bigint]; END IF;
      RETURN old.reply;
    END IF;
  END IF;

  FOR counts IN 0 .. 1 LOOP
    EXIT WHEN counts = 1 AND NOT agreed;
    answer := ARRAY[0::bigint, 0];
    skip := 0;
    FOR i IN 1 .. cardinality(keys) LOOP
      own := args[skip + 1 : skip + sizes[i]];
      skip := skip + sizes[i];
      SELECT s.numbers, s.dies INTO held FROM seki.state s WHERE s.key = keys[i];
      IF held.dies <= now THEN held.numbers := '{}'; END IF;
      SELECT * INTO j FROM seki.judge_1(kinds[i], held.numbers, own, cost, now);
      IF j.fits IS NULL THEN RETURN ARRAY[-1::bigint, i, j.at]; END IF;
      agreed := agreed AND j.fits;
      IF counts = 0 THEN
        created := created + (held.dies <= now)::int;
        answer := answer || ARRAY[j.fits::int::bigint, j.remaining, j.retry, j.reset, j.at];
      ELSE
        UPDATE seki.state s SET numbers = j.after, dies = now + seki.up_1(j.after_reset, 1000) * 1000 + 1000000 WHERE s.key = keys[i];
        answer := answer || ARRAY[1::bigint, j.after_remaining, 0, j.after_reset, j.at];
      END IF;
    END LOOP;
  END LOOP;
  IF NOT agreed THEN
    -- A refusal leaves nothing behind, and a clock that goes back revives nothing.
    DELETE FROM seki.state s WHERE s.key = ANY (keys) AND s.dies <= now;
    created := 0;
  END IF;
  answer[2] := agreed::int;
  answer := answer || created;
  IF memo <> '' THEN
    UPDATE seki.record r SET asks = asked, reply = ARRAY[1::bigint] || answer[2:], dies = now + keep WHERE r.key = memo;
  END IF;
  RETURN answer;
END $$;

-- Takes back one decision, at most once. ats are the times when it was
-- counted. Returns 1 if this call gave something back.
CREATE OR REPLACE FUNCTION seki.return_1(
  asked text, cost bigint, memo text, keys text[], kinds text[], args bigint[], sizes int[], ats bigint[], test_now bigint) RETURNS bigint
LANGUAGE plpgsql AS $$
DECLARE
  now bigint; own bigint[]; skip int := 0; held record; old record; after bigint[];
BEGIN
  IF test_now IS NULL THEN PERFORM seki.strict_1(); END IF;
  SELECT r.asks, r.reply, r.dies INTO old FROM seki.record r WHERE r.key = memo FOR UPDATE;
  -- Without a record, nobody knows whether it was given back already.
  IF NOT FOUND THEN RETURN 0; END IF;
  PERFORM seki.lock_1(keys);
  now := coalesce(test_now, (extract(epoch FROM clock_timestamp()) * 1000000)::bigint);
  IF old.dies <= now OR old.asks <> asked OR old.reply[1] <> 1 OR old.reply[2] <> 1 THEN RETURN 0; END IF;
  PERFORM seki.forget_1(keys, now);
  FOR i IN 1 .. cardinality(keys) LOOP
    own := args[skip + 1 : skip + sizes[i]];
    skip := skip + sizes[i];
    SELECT s.numbers INTO held FROM seki.state s WHERE s.key = keys[i];
    after := seki.give_1(kinds[i], held.numbers, own, cost, ats[i], now);
    IF after IS NOT NULL THEN UPDATE seki.state s SET numbers = after WHERE s.key = keys[i]; END IF;
  END LOOP;
  UPDATE seki.record r SET reply[1] = 2 WHERE r.key = memo;
  RETURN 1;
END $$;

-- Removes at most 1000 rows of each table that equal no state.
CREATE OR REPLACE FUNCTION seki.clean_1() RETURNS bigint
LANGUAGE plpgsql AS $$
DECLARE
  now bigint := (extract(epoch FROM clock_timestamp()) * 1000000)::bigint;
  a bigint; b bigint;
BEGIN
  DELETE FROM seki.state WHERE key IN (SELECT s.key FROM seki.state s WHERE s.dies < now LIMIT 1000 FOR UPDATE SKIP LOCKED);
  GET DIAGNOSTICS a = ROW_COUNT;
  DELETE FROM seki.record WHERE key IN (SELECT r.key FROM seki.record r WHERE r.dies < now LIMIT 1000 FOR UPDATE SKIP LOCKED);
  GET DIAGNOSTICS b = ROW_COUNT;
  RETURN a + b;
END $$;
