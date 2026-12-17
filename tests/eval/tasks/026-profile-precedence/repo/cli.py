from profiles import select

def run(args, env, config):
    return select(args.profile, env, config)
