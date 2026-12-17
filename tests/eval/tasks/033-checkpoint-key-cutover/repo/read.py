from key import key

def resume(store, project, job):
    return store.get(key(project, job), 0)
