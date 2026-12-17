-- E3 replay only. One atomic Redis invocation per recorded begin/commit/settle.
local key = KEYS[1]
local op = cjson.decode(ARGV[1])
local literal = ARGV[2] == 'literal'
local flat = redis.call('HGETALL', key)
local s = {n=0, ver=0, pend={}, prov={}}
for i = 1, #flat, 2 do s[flat[i]] = cjson.decode(flat[i+1]) end

local function write(result)
    for _, field in ipairs({'lin', 'lease', 'pin', 'rate', 'n', 'ver', 'pend', 'prov'}) do
        if s[field] == nil then
            redis.call('HDEL', key, field)
        else
            redis.call('HSET', key, field, cjson.encode(s[field]))
        end
    end
    return cjson.encode({result=result, snapshot=s})
end

local function no_write(result)
    return cjson.encode({result=result, snapshot=s})
end

local function add_pending(a, model, seq, count)
    s.pend[a] = {m=model, seq=seq, c=count}
    local oldest, total = nil, 0
    for id, item in pairs(s.pend) do
        total = total + 1
        if not oldest or item.seq < s.pend[oldest].seq then oldest = id end
    end
    if total > 4 then s.pend[oldest] = nil end
end

local pin_seq = s.pin and s.pin.seq or 0
if op.action == 'begin' then
    local old, lin = s.lin, op.lineage
    local same = old and old.c == lin.c and old.h == lin.h
    local forward = old and old.c < lin.c and op.prefixes[tostring(old.c)] == old.h
    local reset = old and not same and not forward
    if reset then
        s.pin, s.lease, s.pend, s.prov = nil, nil, {}, {}
    end
    s.n, s.ver, s.lin = s.n + 1, s.ver + 1, lin
    local peer = nil
    for _, item in pairs(s.pend) do
        if not peer or item.seq > peer.seq then peer = item end
    end
    local model = s.pin and s.pin.m or 'route-a'
    if same and peer and peer.c == lin.c then
        model = peer.m
    elseif (op.ask or reset) and not s.lease and not op.retry then
        s.lease = op.attempt
        return write({mode='decide', seq=s.n, ver=s.ver})
    elseif not literal and forward and peer and peer.c == lin.c - 2 and peer.seq > pin_seq then
        model = peer.m
    end
    add_pending(op.attempt, model, s.n, lin.c)
    return write({mode='pinned', model=model, seq=s.n})
elseif op.action == 'commit' then
    if s.ver ~= op.ver or s.lease ~= op.attempt then
        if s.lease == op.attempt then
            s.lease, s.ver = nil, s.ver + 1
            return write({mode='conflict'})
        end
        return no_write({mode='conflict'})
    end
    add_pending(op.attempt, op.model, op.seq, s.lin.c)
    if literal then s.rate = op.model end
    s.lease, s.ver = nil, s.ver + 1
    return write({mode='committed', model=op.model, seq=op.seq})
elseif op.action == 'settle' then
    local entry = s.pend[op.attempt]
    if not entry or entry.seq ~= op.seq then return no_write({effect='unknown'}) end
    if op.kind == 'failure' then return no_write({effect='retained'}) end
    s.pend[op.attempt], s.ver = nil, s.ver + 1
    if op.kind == 'apply_rejected' then return write({effect='rejected'}) end
    if entry.seq < pin_seq then return write({effect='stale'}) end
    s.pin = {m=op.served, seq=entry.seq}
    s.prov[tostring(entry.c)] = op.fingerprint
    return write({effect='settled'})
end
error('unknown E3 operation')
