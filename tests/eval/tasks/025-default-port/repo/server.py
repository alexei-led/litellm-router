from settings import listen_port

def run(env, bind):
    bind(listen_port(env))
