def parse(lines):
    return [dict(zip(("id", "depot", "state"), line.split(","))) for line in lines]
