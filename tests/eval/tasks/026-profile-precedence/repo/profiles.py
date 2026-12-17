from defaults import PROFILE

def select(argument, env, config):
    name = config.get("profile") or PROFILE
    if env.get("WORK_PROFILE"):
        name = env["WORK_PROFILE"]
    return argument or name
